package doctor

import (
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/wslkit/skrog/internal/winlisten"
)

func lanFacts(holders map[int]winlisten.Holder, ports ...PublishedPort) Facts {
	return Facts{
		EngineReachable: true,
		PublishScopeLAN: true,
		PublishedPorts:  ports,
		PortHolders:     holders,
		PortHoldersRead: holders != nil,
	}
}

func tcp(port int) PublishedPort {
	return PublishedPort{Container: "web", HostIP: "0.0.0.0", HostPort: port, Proto: "tcp"}
}

func TestRelayHoldingEveryPortIsOK(t *testing.T) {
	r := portsResult(t, lanFacts(map[int]winlisten.Holder{8080: {Skrog: true}, 9000: {Skrog: true}}, tcp(8080), tcp(9000)))
	if r.Status != OK || !strings.Contains(r.Summary, "relayed") {
		t.Errorf("%v %q", r.Status, r.Summary)
	}
}

// The case #540 named: IIS (HTTP.sys, System pid 4) already holds 80, so the
// relay cannot bind it and a LAN client reaches IIS instead of the container.
func TestPortHeldBySomethingElseWarnsAndNamesIt(t *testing.T) {
	r := portsResult(t, lanFacts(map[int]winlisten.Holder{
		80:   {Others: []string{"System (pid 4)"}},
		8080: {Skrog: true},
	}, tcp(80), tcp(8080)))
	if r.Status != Warn {
		t.Fatalf("status = %v, want Warn: %q", r.Status, r.Summary)
	}
	if !strings.Contains(r.Summary, "80 held by System (pid 4)") || strings.Contains(r.Summary, "8080") {
		t.Errorf("summary should name the held port and its holder, and only it: %q", r.Summary)
	}
	if !strings.Contains(r.Remedy, "free host port") {
		t.Errorf("remedy: %q", r.Remedy)
	}
}

// Nobody on the port: the supervisor is behind or not running.
func TestPortWithNoHolderWarns(t *testing.T) {
	r := portsResult(t, lanFacts(map[int]winlisten.Holder{}, tcp(5000)))
	if r.Status != Warn || !strings.Contains(r.Summary, "5000 not relayed") {
		t.Errorf("%v %q", r.Status, r.Summary)
	}
}

// A failed read is not a finding: say it could not be checked, do not warn.
func TestUnreadSocketTableStaysOK(t *testing.T) {
	f := lanFacts(nil, tcp(8080))
	f.PortHoldersErr = "access denied"
	r := portsResult(t, f)
	if r.Status != OK || !strings.Contains(r.Summary, "could not be checked: access denied") {
		t.Errorf("%v %q", r.Status, r.Summary)
	}
}

// UDP is not relayed, and the summary says so rather than calling it relayed.
func TestUDPPortsAreNamedAsLocal(t *testing.T) {
	udp := PublishedPort{Container: "dns", HostIP: "0.0.0.0", HostPort: 53, Proto: "udp"}
	r := portsResult(t, lanFacts(map[int]winlisten.Holder{8080: {Skrog: true}}, tcp(8080), udp))
	if r.Status != OK || !strings.Contains(r.Summary, "UDP port 53 stays on this machine") {
		t.Errorf("%v %q", r.Status, r.Summary)
	}
	r = portsResult(t, lanFacts(map[int]winlisten.Holder{}, udp))
	if r.Status != OK || !strings.Contains(r.Summary, "nothing published is TCP") {
		t.Errorf("UDP only: %v %q", r.Status, r.Summary)
	}
}

// The gatherer reads the table only when the answer is used.
func TestRelayableFilter(t *testing.T) {
	ports := []PublishedPort{
		tcp(8080),
		{HostIP: "127.0.0.1", HostPort: 5432, Proto: "tcp"},
		{HostIP: "0.0.0.0", HostPort: 53, Proto: "udp"},
	}
	got := relayable(ports)
	if len(got) != 1 || got[0].HostPort != 8080 {
		t.Errorf("relayable = %+v", got)
	}
}

// The real table type flows through Holders into the check unchanged.
func TestHoldersFromListenerRows(t *testing.T) {
	old := listWindowsListeners
	t.Cleanup(func() { listWindowsListeners = old })
	listWindowsListeners = func() ([]winlisten.Listener, error) { return nil, errors.New("unused") }

	h := winlisten.Holders([]winlisten.Listener{
		{Addr: netip.MustParseAddr("::"), Port: 443, PID: 4, Process: "System"},
		{Addr: netip.MustParseAddr("0.0.0.0"), Port: 8443, PID: 99, Process: "skrog.exe"},
	})
	r := portsResult(t, lanFacts(h, tcp(443), tcp(8443)))
	if r.Status != Warn || !strings.Contains(r.Summary, "443 held by System (pid 4)") {
		t.Errorf("%v %q", r.Status, r.Summary)
	}
}
