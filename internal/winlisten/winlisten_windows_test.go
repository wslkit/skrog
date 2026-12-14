//go:build windows

package winlisten

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The live table must show a socket this test opens, on the port it got, owned
// by this process.
func TestListSeesOurOwnListener(t *testing.T) {
	for _, network := range []string{"tcp4", "tcp6"} {
		addr := "0.0.0.0:0"
		if network == "tcp6" {
			addr = "[::]:0"
		}
		ln, err := net.Listen(network, addr)
		if err != nil {
			t.Logf("%s: %v (skipped)", network, err)
			continue
		}
		defer ln.Close()
		port := ln.Addr().(*net.TCPAddr).Port

		ls, err := List()
		if err != nil {
			t.Fatal(err)
		}
		self, _ := os.Executable()
		found := false
		for _, l := range ls {
			if l.Port == port && l.Wildcard() && int(l.PID) == os.Getpid() {
				found = true
				if !strings.EqualFold(l.Process, filepath.Base(self)) {
					t.Errorf("%s: process %q, want %q", network, l.Process, filepath.Base(self))
				}
			}
		}
		if !found {
			t.Errorf("%s: our listener on %d is not in the table (%d rows)", network, port, len(ls))
		}
	}
}
