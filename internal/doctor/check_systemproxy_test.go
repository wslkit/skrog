package doctor

import (
	"errors"
	"testing"

	"github.com/wslkit/skrog/internal/winproxy"
)

func TestCheckSystemProxy(t *testing.T) {
	corp := winproxy.Resolved{Proxy: "http://proxy.corp:8080", Source: "manual"}
	local := winproxy.Resolved{Proxy: "http://127.0.0.1:9000", Source: "setup script http://127.0.0.1:9000/x.pac"}
	none := winproxy.Resolved{Source: "none"}
	cases := []struct {
		name string
		f    Facts
		want Status
	}{
		{"Windows uses none, engine none", Facts{WindowsProxy: none}, Skip},
		{"Windows uses none, engine follows", Facts{Proxy: "system", WindowsProxy: none}, OK},
		{"Windows has a proxy, engine none", Facts{WindowsProxy: corp}, Warn},
		{"engine follows Windows", Facts{Proxy: "system", WindowsProxy: corp}, OK},
		{"same fixed proxy", Facts{Proxy: "http://PROXY.corp:8080/", WindowsProxy: corp}, OK},
		{"different fixed proxy", Facts{Proxy: "http://old.corp:3128", WindowsProxy: corp}, Warn},
		{"local agent under NAT, engine none", Facts{WindowsProxy: local}, Skip},
		{"local agent under NAT, engine follows", Facts{Proxy: "system", WindowsProxy: local}, OK},
		{"local agent under mirrored, engine none", Facts{WindowsProxy: local, WSLNetworkingMode: "mirrored"}, Warn},
		{"unreadable, engine follows", Facts{Proxy: "system", WindowsProxyErr: errors.New("x")}, Warn},
		{"unreadable, engine fixed", Facts{Proxy: "http://p:1", WindowsProxyErr: errors.New("x")}, Skip},
	}
	c := checkSystemProxy()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := c.Run(tc.f); got.Status != tc.want {
				t.Errorf("status = %v (%s), want %v", got.Status, got.Summary, tc.want)
			}
		})
	}
}
