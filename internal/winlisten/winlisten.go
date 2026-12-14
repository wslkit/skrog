// Package winlisten lists the TCP sockets listening on the Windows side, with
// the process that owns each, so `skrog doctor` can say what actually holds a
// port rather than inferring it (#540).
package winlisten

import (
	"net/netip"
	"path/filepath"
	"strings"
)

// Listener is one listening TCP socket.
type Listener struct {
	Addr netip.Addr
	Port int
	PID  uint32
	// Process is the owning executable's file name (skrog.exe), "System" for
	// PID 4 -- which is HTTP.sys, and so IIS and every other http.sys user --
	// or "" when it could not be read.
	Process string
}

// Wildcard reports whether the socket listens on every interface of its
// address family (0.0.0.0 or ::), which is what a LAN client needs.
func (l Listener) Wildcard() bool { return l.Addr.IsUnspecified() }

// IsSkrog reports whether a Skrog process owns the socket.
func (l Listener) IsSkrog() bool {
	name := strings.ToLower(strings.TrimSuffix(filepath.Base(l.Process), filepath.Ext(l.Process)))
	return name == "skrog" || name == "skrogw"
}

// Holder describes who holds a port on every interface, for one port.
type Holder struct {
	// Skrog is true when a Skrog process holds it: the relay is there.
	Skrog bool
	// Others are the other processes holding it on a wildcard address, as
	// "name (pid N)".
	Others []string
}

// Holders indexes the wildcard listeners by port.
func Holders(ls []Listener) map[int]Holder {
	out := map[int]Holder{}
	seen := map[string]bool{}
	for _, l := range ls {
		if !l.Wildcard() {
			continue
		}
		h := out[l.Port]
		if l.IsSkrog() {
			h.Skrog = true
		} else {
			name := l.Process
			if name == "" {
				name = "unknown process"
			}
			d := name + " (pid " + itoa(l.PID) + ")"
			key := itoa(uint32(l.Port)) + "/" + d
			if !seen[key] {
				seen[key] = true
				h.Others = append(h.Others, d)
			}
		}
		out[l.Port] = h
	}
	return out
}

func itoa(n uint32) string {
	if n == 0 {
		return "0"
	}
	var b [10]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
