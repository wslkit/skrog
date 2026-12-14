// Package winproxy reads the proxy Windows uses and turns it into what dockerd
// takes: one proxy URL and a NO_PROXY list (#659).
//
// `network.proxy system` exists for the laptop that moves between office and
// home, or whose proxy comes from a PAC file: a fixed URL in Skrog's settings
// is wrong half the time there. The settings read are the current user's
// (Settings > Network > Proxy, the same ones the browser uses), and a PAC
// script or auto-detection is resolved by WinHTTP for the registry the engine
// pulls from.
//
// Parsing is portable and tested everywhere; reading the settings is Windows
// only (winproxy_windows.go).
package winproxy

import (
	"context"
	"fmt"
	"strings"
)

// DefaultTarget is the URL a PAC script is asked about: Docker Hub, where an
// engine's pulls go unless a mirror says otherwise. A PAC that sends different
// hosts to different proxies can't be expressed as one HTTPS_PROXY, so one
// answer is taken and the docs say which.
const DefaultTarget = "https://registry-1.docker.io/v2/"

// Settings are the current user's proxy settings, as Windows stores them.
type Settings struct {
	AutoDetect bool   // "Automatically detect settings" (WPAD)
	PACURL     string // "Use setup script"
	Proxy      string // the manual proxy, Windows' own format
	Bypass     string // the manual bypass list, ';'-separated
}

// Resolved is what the engine gets.
type Resolved struct {
	// Proxy is http://host:port, or empty for a direct connection.
	Proxy string
	// NoProxy is the bypass list in NO_PROXY form, comma-separated.
	NoProxy string
	// Source says where Proxy came from, for status, doctor and the log.
	Source string
	// Dropped are bypass entries NO_PROXY has no way to say.
	Dropped []string
}

// Resolve reads the current user's settings and resolves them for target.
// Off Windows, or with nothing configured, it returns a direct connection.
func Resolve(ctx context.Context, target string) (Resolved, error) {
	s, err := current()
	if err != nil {
		return Resolved{}, err
	}
	return resolve(ctx, s, target, forURL)
}

// resolve is Resolve with the settings and the PAC lookup passed in.
func resolve(ctx context.Context, s Settings, target string,
	lookup func(ctx context.Context, s Settings, target string) (proxy, bypass string, err error)) (Resolved, error) {

	manual := func(source string) Resolved {
		r := Resolved{Proxy: ProxyURL(s.Proxy), Source: source}
		r.NoProxy, r.Dropped = NoProxy(s.Bypass)
		if r.Proxy == "" {
			r.Source = "none"
			r.NoProxy, r.Dropped = "", nil
		}
		return r
	}

	if s.AutoDetect || s.PACURL != "" {
		how := "auto-detect"
		if s.PACURL != "" {
			how = "setup script " + s.PACURL
		}
		proxy, bypass, err := lookup(ctx, s, target)
		switch {
		case err == nil && proxy == "":
			// The script answered DIRECT for the registry.
			return Resolved{Source: how + " (DIRECT)"}, nil
		case err == nil:
			r := Resolved{Proxy: ProxyURL(proxy), Source: how}
			if bypass == "" {
				bypass = s.Bypass
			}
			r.NoProxy, r.Dropped = NoProxy(bypass)
			return r, nil
		case s.Proxy != "":
			// Windows does the same: no script found, so the manual proxy.
			return manual(fmt.Sprintf("manual (%s gave no answer: %v)", how, err)), nil
		case s.PACURL != "":
			// A setup script that can't be read is a broken setting, not "no
			// proxy": an engine that silently goes direct fails every pull
			// behind a proxy that requires it.
			return Resolved{}, fmt.Errorf("resolving the proxy with %s: %w", how, err)
		default:
			// Auto-detect on with nothing to find is Windows' default on most
			// home networks: a direct connection.
			return Resolved{Source: "none (auto-detect found no proxy)"}, nil
		}
	}
	return manual("manual"), nil
}

// ProxyURL turns Windows' proxy string into one URL. Windows writes either
// "host:port", or per-scheme "http=host:port;https=host:port", and a PAC
// answer can list several ("a:8080; b:8080"). The HTTPS entry wins, then
// HTTP, then an unlabeled one; the first of a list is taken.
func ProxyURL(raw string) string {
	var plain, httpP, httpsP string
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == ';' || r == ' ' || r == '\t' }) {
		k, v, labeled := strings.Cut(part, "=")
		switch {
		case !labeled:
			if plain == "" {
				plain = part
			}
		case strings.EqualFold(k, "https") && httpsP == "":
			httpsP = v
		case strings.EqualFold(k, "http") && httpP == "":
			httpP = v
		}
	}
	p := httpsP
	if p == "" {
		p = httpP
	}
	if p == "" {
		p = plain
	}
	if p == "" {
		return ""
	}
	// A PAC answer is "PROXY host:port"; WinHTTP strips the keyword, but a
	// scheme can still arrive. Only http:// is meaningful for a forward proxy
	// written this way.
	if strings.Contains(p, "://") {
		return p
	}
	return "http://" + p
}

// NoProxy turns Windows' bypass list into NO_PROXY form: entries separated by
// ';' (or whitespace), wildcards as leading dots, and IPv4 wildcards as CIDR.
// What NO_PROXY can't express is returned in dropped, so it can be reported.
func NoProxy(bypass string) (noProxy string, dropped []string) {
	var out []string
	seen := map[string]bool{}
	add := func(v string) {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	for _, e := range strings.FieldsFunc(bypass, func(r rune) bool { return r == ';' || r == ',' || r == ' ' || r == '\t' }) {
		e = strings.TrimSpace(e)
		switch {
		case e == "":
		case strings.EqualFold(e, "<local>"):
			// "Bypass for local addresses": every dotless host name. NO_PROXY
			// has no form for that; loopback is the part that matters to an
			// engine, and is bypassed anyway.
			add("localhost")
			add("127.0.0.1")
		case strings.HasPrefix(e, "*."):
			add(e[1:]) // *.corp.example -> .corp.example
		case !strings.Contains(e, "*"):
			add(e)
		default:
			if cidr, ok := wildcardCIDR(e); ok {
				add(cidr)
			} else {
				dropped = append(dropped, e)
			}
		}
	}
	return strings.Join(out, ","), dropped
}

// wildcardCIDR turns "10.*", "192.168.*" or "172.16.*.*" into a CIDR. A
// wildcard anywhere but the trailing octets has no CIDR form.
func wildcardCIDR(e string) (string, bool) {
	octets := strings.Split(e, ".")
	if len(octets) > 4 {
		return "", false
	}
	var fixed []string
	for i, o := range octets {
		if o == "*" {
			for _, rest := range octets[i:] {
				if rest != "*" {
					return "", false
				}
			}
			break
		}
		if !isOctet(o) {
			return "", false
		}
		fixed = append(fixed, o)
	}
	if len(fixed) == 0 || len(fixed) == 4 {
		return "", false
	}
	bits := 8 * len(fixed)
	for len(fixed) < 4 {
		fixed = append(fixed, "0")
	}
	return fmt.Sprintf("%s/%d", strings.Join(fixed, "."), bits), true
}

func isOctet(s string) bool {
	if s == "" || len(s) > 3 {
		return false
	}
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
		n = n*10 + int(r-'0')
	}
	return n <= 255
}

// IsLoopback reports whether proxyURL points at the machine itself: a local
// agent such as a VPN client's or a security product's proxy, or px. Windows
// reaches it; the engine, inside WSL, reaches it only with mirrored
// networking, because under NAT 127.0.0.1 is the distro's own loopback.
func IsLoopback(proxyURL string) bool {
	host := proxyURL
	if _, rest, ok := strings.Cut(host, "://"); ok {
		host = rest
	}
	if i := strings.LastIndex(host, "@"); i >= 0 {
		host = host[i+1:]
	}
	host, _, _ = strings.Cut(host, "/")
	if strings.HasPrefix(host, "[") {
		host, _, _ = strings.Cut(host[1:], "]")
	} else if i := strings.LastIndex(host, ":"); i >= 0 {
		host = host[:i]
	}
	host = strings.ToLower(host)
	return host == "localhost" || host == "::1" || strings.HasPrefix(host, "127.")
}
