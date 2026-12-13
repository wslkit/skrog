package doctor

import (
	"strings"
	"testing"
)

// The routes this machine might have: WSL's NAT network, a VPN, a LAN, and
// the ones the check must ignore.
var someRoutes = []HostRoute{
	{"0.0.0.0/0", "Wi-Fi"},
	{"127.0.0.0/8", "Loopback Pseudo-Interface 1"},
	{"169.254.0.0/16", "Ethernet"},
	{"224.0.0.0/4", "Wi-Fi"},
	{"255.255.255.255/32", "Wi-Fi"},
	{"192.168.1.0/24", "Wi-Fi"},
	{"192.168.1.20/32", "Wi-Fi"},
	{"172.24.160.0/20", "vEthernet (WSL (Hyper-V firewall))"},
}

func subnetsResult(nets []DockerNetwork, routes []HostRoute) Result {
	return checkSubnets().Run(Facts{EngineReachable: true, DockerNetworks: nets, HostRoutes: routes, HostRoutesRead: true})
}

func TestSubnetsNoOverlapIsOK(t *testing.T) {
	r := subnetsResult([]DockerNetwork{{"bridge", "172.17.0.0/16"}, {"app_default", "172.18.0.0/16"}}, someRoutes)
	if r.Status != OK {
		t.Errorf("%v %q, want OK: the default, host-route, loopback, link-local and multicast routes must not count", r.Status, r.Summary)
	}
}

// A VPN routing 172.16.0.0/12 swallows the default bridge and every compose
// network: the case Docker Desktop users meet as "works off the VPN".
func TestSubnetsVPNOverlapWarnsWithAWorkingRemedy(t *testing.T) {
	routes := append(append([]HostRoute{}, someRoutes...), HostRoute{"172.16.0.0/12", "PANGP Virtual Ethernet Adapter"})
	r := subnetsResult([]DockerNetwork{{"bridge", "172.17.0.0/16"}, {"app_default", "172.18.0.0/16"}}, routes)
	if r.Status != Warn {
		t.Fatalf("%v %q, want Warn", r.Status, r.Summary)
	}
	joined := strings.Join(r.Detail, "\n")
	for _, want := range []string{"bridge (172.17.0.0/16)", "app_default (172.18.0.0/16)", "PANGP"} {
		if !strings.Contains(joined, want) {
			t.Errorf("detail lacks %q:\n%s", want, joined)
		}
	}
	for _, want := range []string{"engine.default-address-pools 10.201.0.0/16:24", "engine.bip 10.202.0.1/24", "restarts a running engine", "recreated"} {
		if !strings.Contains(r.Remedy, want) {
			t.Errorf("remedy lacks %q:\n%s", want, r.Remedy)
		}
	}
}

// WSL's NAT network landing on a compose network's range; bip is not offered
// when the default bridge is fine.
func TestSubnetsWSLNetworkOverlap(t *testing.T) {
	r := subnetsResult([]DockerNetwork{{"bridge", "172.17.0.0/16"}, {"web_default", "172.24.0.0/16"}}, someRoutes)
	if r.Status != Warn || !strings.Contains(strings.Join(r.Detail, "\n"), "web_default") {
		t.Fatalf("%v %v, want a warning about web_default", r.Status, r.Detail)
	}
	if strings.Contains(r.Remedy, "engine.bip") {
		t.Errorf("bip offered although the default bridge does not overlap:\n%s", r.Remedy)
	}
}

// With 10.0.0.0/8 routed (a common corporate setup) every 10.x candidate is
// taken, so the suggestion must come from elsewhere, and the two suggestions
// must not overlap each other.
func TestFreePoolsAvoidsACorporateTenSlashEight(t *testing.T) {
	got := freePools([]DockerNetwork{{"bridge", "10.201.0.0/16"}}, []HostRoute{{"10.0.0.0/8", "VPN"}}, 2)
	if len(got) != 2 || got[0] != "192.168.248.0/21" || got[1] != "192.168.240.0/21" {
		t.Errorf("freePools = %v", got)
	}
}

func TestSubnetsSkips(t *testing.T) {
	if r := checkSubnets().Run(Facts{}); r.Status != Skip {
		t.Errorf("engine down: %v, want Skip", r.Status)
	}
	if r := subnetsResult(nil, someRoutes); r.Status != Skip {
		t.Errorf("no networks: %v, want Skip", r.Status)
	}
}

func TestParseRoutes(t *testing.T) {
	one := parseRoutes([]byte(`{"DestinationPrefix":"10.0.0.0/8","InterfaceAlias":"VPN"}`))
	many := parseRoutes([]byte(`[{"DestinationPrefix":"0.0.0.0/0","InterfaceAlias":"Wi-Fi"},{"DestinationPrefix":"10.0.0.0/8","InterfaceAlias":"VPN"}]`))
	if len(one) != 1 || one[0].Prefix != "10.0.0.0/8" || len(many) != 2 || many[1].Interface != "VPN" {
		t.Errorf("one=%v many=%v", one, many)
	}
	if parseRoutes(nil) != nil || parseRoutes([]byte("garbage")) != nil {
		t.Error("unparseable input should give nothing")
	}
}

// A full-tunnel VPN (OpenVPN's redirect-gateway def1, and others) installs
// 0.0.0.0/1 and 128.0.0.0/1 instead of replacing the default route. Those
// are a default route in pieces, not a network to avoid.
func TestSubnetsIgnoresADefaultRouteInPieces(t *testing.T) {
	routes := append(append([]HostRoute{}, someRoutes...),
		HostRoute{"0.0.0.0/1", "OpenVPN TAP"}, HostRoute{"128.0.0.0/1", "OpenVPN TAP"})
	r := subnetsResult([]DockerNetwork{{"bridge", "172.17.0.0/16"}}, routes)
	if r.Status != OK {
		t.Errorf("%v %q %v, want OK: /1 routes are a default route", r.Status, r.Summary, r.Detail)
	}
	if got := freePools(nil, routes, 2); len(got) != 2 {
		t.Errorf("freePools = %v, want two suggestions despite the /1 routes", got)
	}
}

// A split-tunnel VPN pushes /32 routes for single hosts. A docker network
// over one cuts that host off, so it counts; an interface's own address
// (a /32 inside its own wider route) does not.
func TestSubnetsCountsAVPNHostRoute(t *testing.T) {
	routes := append(append([]HostRoute{}, someRoutes...), HostRoute{"172.17.5.10/32", "PANGP Virtual Ethernet Adapter"})
	r := subnetsResult([]DockerNetwork{{"bridge", "172.17.0.0/16"}}, routes)
	if r.Status != Warn || !strings.Contains(strings.Join(r.Detail, "\n"), "172.17.5.10/32") {
		t.Errorf("%v %v, want a warning naming the VPN host route", r.Status, r.Detail)
	}
	own := subnetsResult([]DockerNetwork{{"lan", "192.168.1.0/28"}},
		[]HostRoute{{"192.168.1.20/32", "Wi-Fi"}, {"192.168.1.0/24", "Wi-Fi"}})
	if strings.Contains(strings.Join(own.Detail, "\n"), "192.168.1.20/32") {
		t.Errorf("an interface's own address was reported as the clash: %v", own.Detail)
	}
}

// A route table that could not be read is not a clean one.
func TestSubnetsSkipsWhenRoutesWereNotRead(t *testing.T) {
	r := checkSubnets().Run(Facts{EngineReachable: true,
		DockerNetworks: []DockerNetwork{{"bridge", "172.17.0.0/16"}}})
	if r.Status != Skip {
		t.Errorf("%v %q, want Skip when Windows' routes were not read", r.Status, r.Summary)
	}
}
