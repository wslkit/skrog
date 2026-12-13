package upgrade

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
)

// TestSourceEnv points `skrog upgrade` at a local stand-in for GitHub, for the
// acceptance suite only (#629).
//
// The suite has to drive a real `upgrade --apply` over a running install to
// catch what #627 shipped (the supervisor stopped and never restarted), and
// it cannot publish a release to do it. So it serves one itself:
//
//	<base>/releases                  the releases API response
//	<base>/download/<tag>/<asset>    the assets, SHA256SUMS included
//
// Only a loopback http URL is accepted. Verification is unchanged, but the
// checksum list comes from the same place as the zip, so an override that
// could name any host would let whoever sets the variable choose the binary.
// Someone who can set it can already replace skrog.exe, but the variable must
// not become an easier way to do that, from a CI file or a shared profile.
// A non-loopback value is an error rather than ignored, so a misconfigured
// test fails loudly instead of upgrading from GitHub.
//
// It is honoured only by a build with the upgradetestsource tag, which the
// acceptance suite sets when it builds the binaries it upgrades. A release
// build refuses to upgrade while it is set. Left set in a CI profile on a
// machine with released binaries, it used to let any local account that could
// bind the loopback port first serve both SHA256SUMS and the zip.
const TestSourceEnv = "SKROG_UPGRADE_TEST_SOURCE"

// TestSource reads TestSourceEnv. ok is false when it is unset.
func TestSource() (releasesURL, assetBase string, ok bool, err error) {
	raw := strings.TrimSpace(os.Getenv(TestSourceEnv))
	if raw == "" {
		return "", "", false, nil
	}
	if !testSourceBuild {
		return "", "", false, fmt.Errorf("%s is set, but only test builds of skrog honour it; unset it to upgrade from GitHub", TestSourceEnv)
	}
	base, err := loopbackBase(raw)
	if err != nil {
		return "", "", false, fmt.Errorf("%s: %w", TestSourceEnv, err)
	}
	return base + "/releases", base + "/download", true, nil
}

func loopbackBase(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%q has a query or fragment; give just the base URL", raw)
	}
	if u.Scheme != "http" {
		return "", fmt.Errorf("%q is not an http:// URL", raw)
	}
	host := u.Hostname()
	if host == "localhost" {
		return strings.TrimRight(u.String(), "/"), nil
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return "", fmt.Errorf("%q is not a loopback address; this override exists only for local tests", raw)
	}
	return strings.TrimRight(u.String(), "/"), nil
}
