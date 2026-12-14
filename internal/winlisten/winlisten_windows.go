//go:build windows

package winlisten

import (
	"fmt"
	"net/netip"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	iphlpapi            = windows.NewLazySystemDLL("iphlpapi.dll")
	procGetExtendedTcpT = iphlpapi.NewProc("GetExtendedTcpTable")
)

const (
	tcpTableOwnerPIDListener = 3 // TCP_TABLE_OWNER_PID_LISTENER
	afInet                   = 2
	afInet6                  = 23
)

// List returns every listening TCP socket, IPv4 and IPv6, with its owner.
func List() ([]Listener, error) {
	v4, err := table(afInet)
	if err != nil {
		return nil, err
	}
	v6, err := table(afInet6)
	if err != nil {
		return nil, err
	}
	all := append(v4, v6...)
	names := map[uint32]string{}
	for i := range all {
		pid := all[i].PID
		if _, ok := names[pid]; !ok {
			names[pid] = processName(pid)
		}
		all[i].Process = names[pid]
	}
	return all, nil
}

// table calls GetExtendedTcpTable for one family, growing the buffer until it
// fits: the table can grow between the sizing call and the read.
func table(family uint32) ([]Listener, error) {
	size := uint32(16 * 1024)
	for attempt := 0; attempt < 5; attempt++ {
		buf := make([]byte, size)
		r, _, _ := procGetExtendedTcpT.Call(
			uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)),
			0, uintptr(family), tcpTableOwnerPIDListener, 0)
		switch windows.Errno(r) {
		case 0:
			return parse(family, buf[:size])
		case windows.ERROR_INSUFFICIENT_BUFFER:
			size += 4096
			continue
		default:
			return nil, fmt.Errorf("GetExtendedTcpTable: %w", windows.Errno(r))
		}
	}
	return nil, fmt.Errorf("GetExtendedTcpTable: table kept growing")
}

// parse decodes MIB_TCPTABLE_OWNER_PID / MIB_TCP6TABLE_OWNER_PID. Ports are in
// network byte order in the low 16 bits of a DWORD.
func parse(family uint32, b []byte) ([]Listener, error) {
	if len(b) < 4 {
		return nil, nil
	}
	n := int(le32(b[0:]))
	var rowSize, off int
	if family == afInet {
		rowSize, off = 24, 4 // state, laddr, lport, raddr, rport, pid
	} else {
		rowSize, off = 56, 4 // laddr[16], lscope, lport, raddr[16], rscope, rport, state, pid
	}
	if off+n*rowSize > len(b) {
		return nil, fmt.Errorf("GetExtendedTcpTable: %d rows do not fit in %d bytes", n, len(b))
	}
	out := make([]Listener, 0, n)
	for i := 0; i < n; i++ {
		r := b[off+i*rowSize : off+(i+1)*rowSize]
		var l Listener
		if family == afInet {
			var a [4]byte
			copy(a[:], r[4:8])
			l.Addr = netip.AddrFrom4(a)
			l.Port = port(r[8:12])
			l.PID = le32(r[20:24])
		} else {
			var a [16]byte
			copy(a[:], r[0:16])
			l.Addr = netip.AddrFrom16(a)
			l.Port = port(r[20:24])
			l.PID = le32(r[52:56])
		}
		out = append(out, l)
	}
	return out, nil
}

func le32(b []byte) uint32 {
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
}

func port(b []byte) int { return int(b[0])<<8 | int(b[1]) }

// processName is the image file name for pid, "System" for PID 4, or "" when
// it cannot be read (another user's elevated process, say).
func processName(pid uint32) string {
	switch pid {
	case 0:
		return "System Idle Process"
	case 4:
		return "System"
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return ""
	}
	return filepath.Base(windows.UTF16ToString(buf[:size]))
}
