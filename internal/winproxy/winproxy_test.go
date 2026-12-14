package winproxy

import (
	"context"
	"errors"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestProxyURL(t *testing.T) {
	for in, want := range map[string]string{
		"":                                     "",
		"proxy.corp:8080":                      "http://proxy.corp:8080",
		"http=web.corp:80;https=sec.corp:8443": "http://sec.corp:8443",
		"http=web.corp:80;ftp=ftp.corp:21":     "http://web.corp:80",
		"ftp=ftp.corp:21":                      "",
		"a.corp:8080; b.corp:8080":             "http://a.corp:8080",
		"HTTPS=sec.corp:8443":                  "http://sec.corp:8443",
		"https://tls-proxy.corp:443":           "https://tls-proxy.corp:443",
		"socks=s.corp:1080;http=web.corp:3128": "http://web.corp:3128",
	} {
		if got := ProxyURL(in); got != want {
			t.Errorf("ProxyURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNoProxy(t *testing.T) {
	cases := []struct {
		in, want string
		dropped  []string
	}{
		{"", "", nil},
		{"<local>", "localhost,127.0.0.1", nil},
		{"*.corp.example;intranet;<local>", ".corp.example,intranet,localhost,127.0.0.1", nil},
		{"10.*;192.168.*;172.16.*.*", "10.0.0.0/8,192.168.0.0/16,172.16.0.0/16", nil},
		{"10.*.1.*;*corp*;256.*", "", []string{"10.*.1.*", "*corp*", "256.*"}},
		{"git.corp ; git.corp", "git.corp", nil},
	}
	for _, c := range cases {
		got, dropped := NoProxy(c.in)
		if got != c.want || !reflect.DeepEqual(dropped, c.dropped) {
			t.Errorf("NoProxy(%q) = %q, %v; want %q, %v", c.in, got, dropped, c.want, c.dropped)
		}
	}
}

func TestResolve(t *testing.T) {
	answer := func(proxy, bypass string, err error) func(context.Context, Settings, string) (string, string, error) {
		return func(context.Context, Settings, string) (string, string, error) { return proxy, bypass, err }
	}
	noScript := errors.New("auto-detection found no proxy script")
	never := answer("", "", errors.New("must not be asked"))

	cases := []struct {
		name   string
		s      Settings
		lookup func(context.Context, Settings, string) (string, string, error)
		want   Resolved
		err    bool
	}{
		{"nothing set", Settings{}, never, Resolved{Source: "none"}, false},
		{"manual proxy and bypass",
			Settings{Proxy: "proxy.corp:8080", Bypass: "*.corp;<local>"}, never,
			Resolved{Proxy: "http://proxy.corp:8080", NoProxy: ".corp,localhost,127.0.0.1", Source: "manual"}, false},
		{"a bypass list alone is no proxy",
			Settings{Bypass: "*.corp"}, never, Resolved{Source: "none"}, false},
		{"setup script answers a proxy",
			Settings{PACURL: "http://wpad.corp/proxy.pac", Bypass: "*.corp"},
			answer("pac.corp:3128", "", nil),
			Resolved{Proxy: "http://pac.corp:3128", NoProxy: ".corp", Source: "setup script http://wpad.corp/proxy.pac"}, false},
		{"setup script answers DIRECT",
			Settings{PACURL: "http://wpad.corp/proxy.pac"}, answer("", "", nil),
			Resolved{Source: "setup script http://wpad.corp/proxy.pac (DIRECT)"}, false},
		{"auto-detect with nothing to find is direct",
			Settings{AutoDetect: true}, answer("", "", noScript),
			Resolved{Source: "none (auto-detect found no proxy)"}, false},
		{"auto-detect with nothing to find falls back to the manual proxy",
			Settings{AutoDetect: true, Proxy: "proxy.corp:8080"}, answer("", "", noScript),
			Resolved{Proxy: "http://proxy.corp:8080", Source: "manual (auto-detect gave no answer: auto-detection found no proxy script)"}, false},
		{"an unreadable setup script is an error, not a direct connection",
			Settings{PACURL: "http://wpad.corp/proxy.pac"}, answer("", "", errors.New("download failed")),
			Resolved{}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := resolve(context.Background(), c.s, DefaultTarget, c.lookup)
			if (err != nil) != c.err {
				t.Fatalf("err = %v, want error %v", err, c.err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("got  %+v\nwant %+v", got, c.want)
			}
		})
	}
}

// Reads this machine's real settings: it must not fail or hang, whatever they are.
func TestResolveOnThisMachine(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows only")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20e9)
	defer cancel()
	r, err := Resolve(ctx, DefaultTarget)
	if err != nil && !strings.Contains(err.Error(), "resolving the proxy") {
		t.Fatalf("Resolve: %v", err)
	}
	t.Logf("this machine: %+v (err %v)", r, err)
}

func TestIsLoopback(t *testing.T) {
	for in, want := range map[string]bool{
		"http://127.0.0.1:9000":       true,
		"http://127.10.0.1:3128":      true,
		"http://localhost:3128":       true,
		"http://[::1]:3128":           true,
		"http://user:pw@127.0.0.1:80": true,
		"http://proxy.corp:8080":      false,
		"http://10.0.0.1:8080":        false,
		"":                            false,
	} {
		if got := IsLoopback(in); got != want {
			t.Errorf("IsLoopback(%q) = %v, want %v", in, got, want)
		}
	}
}
