package doctor

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// checkPublishedPorts reports that a published port is reachable from this
// machine only (#507).
//
// `docker run -p 8080:80` looks like it worked from every angle a user can see:
// the container is healthy, `docker ps` shows the mapping, and
// `curl http://localhost:8080` answers. A phone on the same wifi gets
// connection refused, and nothing anywhere says why.
//
// Under WSL2's default NAT networking dockerd publishes 0.0.0.0:8080 INSIDE the
// distro, and WSL's localhostForwarding relay binds 127.0.0.1 on the Windows
// side and nothing else. Measured on the reporter's machine; docs/ports.md has
// the numbers and the listening socket.
//
// Not #163, which was published ports unreachable even from loopback under
// MIRRORED networking, and is fixed. Here loopback works. That is also why this
// stayed invisible: the acceptance stage #163 added fetches 127.0.0.1, so it
// passes and always will.
//
// Silent unless a port is actually published, for the reason checkMultiArch is
// silent: a standing warning about something nobody is using is what teaches
// people to skim doctor output.
func checkPublishedPorts() Check {
	c := Check{Name: "published-ports", Title: "published ports beyond this machine"}
	c.Run = func(f Facts) Result {
		if !f.EngineReachable {
			return result(c, Skip, "engine is not running, so nothing is published")
		}
		if len(f.PublishedPorts) == 0 {
			return result(c, Skip, "no container is publishing a port")
		}
		// A port published on loopback is local by request: not a finding,
		// and never relayed.
		var ports []PublishedPort
		for _, p := range f.PublishedPorts {
			if !LoopbackOnly(p) {
				ports = append(ports, p)
			}
		}
		if len(ports) == 0 {
			return result(c, Skip, "every published port is bound to loopback, so it stays on this machine by request")
		}

		list := describePorts(ports)

		// Mirrored networking gives the distro the host's own interfaces, so a
		// published port lands on them without any of this.
		if strings.EqualFold(f.WSLNetworkingMode, "mirrored") {
			return result(c, OK, fmt.Sprintf(
				"%s reachable beyond this machine (WSL networking is mirrored)", list))
		}
		if f.PublishScopeLAN {
			return judgeRelay(c, f, ports, list)
		}

		r := result(c, Warn, fmt.Sprintf(
			"%s reachable from this machine only", list))
		r.Detail = []string{
			"dockerd publishes inside the distro and WSL's own forwarder binds 127.0.0.1",
			"on the Windows side, so nothing else on your network can reach the container.",
			"Testing a web app from your phone is the usual way people meet this.",
		}
		r.Remedy = "`skrog config set network.publish-scope lan` relays published ports to " +
			"every interface (opt-in: it puts your containers on the network). " +
			"Or switch WSL to mirrored networking (Windows 11 22H2+) with " +
			"`skrog config set wsl.networking-mode mirrored` and `skrog wsl-config apply`, " +
			"which changes every WSL distro on the machine. Neither is needed if localhost is all you use."
		return r
	}
	return c
}

// judgeRelay checks what actually holds each relayable port on the Windows
// side (#540). The relay logs a port it could not bind to supervisor.log and
// carries on, so "publish-scope is lan" alone used to read as OK while IIS,
// SMB or another program held the port and a LAN client reached that instead.
func judgeRelay(c Check, f Facts, ports []PublishedPort, list string) Result {
	var udp []PublishedPort
	for _, p := range ports {
		if !strings.EqualFold(p.Proto, "tcp") {
			udp = append(udp, p)
		}
	}
	tcp := relayable(ports)
	udpNote := ""
	if len(udp) > 0 {
		udpNote = fmt.Sprintf("; UDP %s stays on this machine (the relay is TCP only)", describePorts(udp))
	}
	if len(tcp) == 0 {
		return result(c, OK, fmt.Sprintf("network.publish-scope is lan, but nothing published is TCP%s", udpNote))
	}
	if !f.PortHoldersRead {
		why := f.PortHoldersErr
		if why == "" {
			why = "not read"
		}
		return result(c, OK, fmt.Sprintf(
			"%s relayed to every interface (network.publish-scope is lan; who holds each port could not be checked: %s)%s",
			describePorts(tcp), why, udpNote))
	}

	var held, missing []string
	seen := map[int]bool{}
	for _, p := range tcp {
		if seen[p.HostPort] {
			continue
		}
		seen[p.HostPort] = true
		h := f.PortHolders[p.HostPort]
		switch {
		case h.Skrog:
		case len(h.Others) > 0:
			held = append(held, fmt.Sprintf("%d held by %s", p.HostPort, strings.Join(h.Others, ", ")))
		default:
			missing = append(missing, strconv.Itoa(p.HostPort))
		}
	}
	if len(held) == 0 && len(missing) == 0 {
		return result(c, OK, fmt.Sprintf(
			"%s relayed to every interface (network.publish-scope is lan)%s", describePorts(tcp), udpNote))
	}
	sort.Strings(held)
	var parts []string
	if len(held) > 0 {
		parts = append(parts, "port "+strings.Join(held, "; port "))
	}
	if len(missing) > 0 {
		parts = append(parts, "port "+strings.Join(missing, ", ")+" not relayed")
	}
	r := result(c, Warn, strings.Join(parts, "; ")+udpNote)
	r.Detail = []string{
		"network.publish-scope is lan, so the supervisor relays published ports to every",
		"interface. A port another program already holds cannot be relayed: a client on",
		"your network reaches that program instead of the container. System (pid 4) is",
		"HTTP.sys, so IIS or another http.sys service on 80 or 443; 445 is SMB.",
		"supervisor.log has a `could not publish a container port beyond loopback` line for each.",
	}
	r.Remedy = "publish on a free host port (`-p 8081:80` instead of `-p 80:80`), or stop what holds " +
		"the port. A port with no holder at all usually means the supervisor has not caught up yet " +
		"or is not running: `skrog status`, then `skrog doctor` again."
	return r
}

// describePorts renders the ports for a one-line summary, bounded so a machine
// running a compose stack does not produce a paragraph.
func describePorts(ports []PublishedPort) string {
	nums := make([]int, 0, len(ports))
	for _, p := range ports {
		nums = append(nums, p.HostPort)
	}
	sort.Ints(nums)

	const max = 4
	shown := nums
	extra := 0
	if len(shown) > max {
		extra = len(shown) - max
		shown = shown[:max]
	}
	parts := make([]string, 0, len(shown))
	for _, n := range shown {
		parts = append(parts, strconv.Itoa(n))
	}
	s := "port " + strings.Join(parts, ", ")
	if len(nums) > 1 {
		s = "ports " + strings.Join(parts, ", ")
	}
	if extra > 0 {
		s += fmt.Sprintf(" and %d more", extra)
	}
	return s
}
