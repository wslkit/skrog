package provision

import (
	"context"
	"strings"
)

// loopbackReplyMark is the packet and connection mark bit the loopback-reply
// fix uses (#592). One bit under a mask, so it leaves every other bit of the
// mark alone; bit 20 is clear of Docker's and Kubernetes' usual marks.
const loopbackReplyMark = "0x100000/0x100000"

// loopbackRepliesScript keeps replies to connections the distro itself opened
// to a loopback-published port inside the distro, under WSL's mirrored
// networking (#592).
//
// Mirrored mode demotes the kernel's "lookup local" rule to pref 2 and puts
// "ipproto tcp lookup 127" (and udp) at pref 1, which routes 127.0.0.1 out
// loopback0 to Windows; only packets arriving on WSL's own interfaces are
// exempted at pref 0. A connection from the distro to 127.0.0.1:5000 is
// DNAT'd to the container and masqueraded, so the reply arrives on docker0
// (or a br-* bridge), is un-NAT'd back to 127.0.0.1, and pref 1 sends it to
// Windows. The request arrives; the reply never does. The registry cache
// (#576) is the main casualty: dockerd times out on the mirror and pulls go
// straight to the upstream.
//
// The fix marks connections OPENED here to 127.0.0.0/8 (mangle OUTPUT, so
// before the DNAT), copies that onto their replies, and routes marked packets
// by the local table ahead of WSL's rules. Keyed on who opened the connection
// rather than on its addresses, because Windows' own localhost connections
// enter through loopback0 with the same 127.0.0.1 source and their replies
// must still go back to Windows -- matching on the original destination alone
// broke Windows -> `-p` ports, which is how the first version failed.
//
// Applied in every networking mode: in NAT mode the kernel's own pref 0
// "lookup local" already does this, so the rule changes nothing, and an
// install that later moves to mirrored mode is covered without a special
// case. Idempotent (-C before -A, grep before ip rule add), because it runs
// on every engine start and on a re-apply to a running one. IPv4 only:
// Docker does not DNAT ::1, it relays it in userspace.
func loopbackRepliesScript() string {
	const (
		comment = `-m comment --comment "skrog #592"`
		out     = "OUTPUT -d 127.0.0.0/8 " + comment + " -j CONNMARK --set-xmark " + loopbackReplyMark
		pre     = "PREROUTING -m conntrack --ctdir REPLY -m connmark --mark " + loopbackReplyMark +
			" " + comment + " -j MARK --set-xmark " + loopbackReplyMark
	)
	return strings.Join([]string{
		"set -e",
		"iptables -t mangle -C " + out + " 2>/dev/null || iptables -t mangle -A " + out,
		"iptables -t mangle -C " + pre + " 2>/dev/null || iptables -t mangle -A " + pre,
		"ip rule | grep -q 'fwmark " + loopbackReplyMark + " lookup local' || " +
			"ip rule add pref 0 fwmark " + loopbackReplyMark + " lookup local",
	}, "\n")
}

// applyLoopbackReplies installs the #592 fix. Best-effort, like the rest of
// the network setup: an engine without it still runs, and the symptom is a
// slow cache that `skrog cache status` names.
func (p *Provisioner) applyLoopbackReplies(ctx context.Context, opts Options) {
	if out, err := p.wsl().Exec(ctx, opts.Distro, "root", "sh", "-c", loopbackRepliesScript()); err != nil {
		p.logger().Warn("could not route loopback replies locally; under mirrored networking "+
			"loopback-published ports (the registry cache) will not answer inside the engine",
			"error", err, "output", strings.TrimSpace(out))
	}
}
