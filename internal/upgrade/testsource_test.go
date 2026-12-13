package upgrade

import "testing"

func TestLoopbackBaseAcceptsOnlyPlainLoopbackHTTP(t *testing.T) {
	for _, good := range []string{"http://127.0.0.1:5123", "http://127.0.0.1:5123/", "http://localhost:80", "http://[::1]:9"} {
		if _, err := loopbackBase(good); err != nil {
			t.Errorf("%s: %v, want accepted", good, err)
		}
	}

	// Anything that could fetch a binary from elsewhere is refused outright,
	// not ignored: a silently ignored override would upgrade from GitHub.
	for _, bad := range []string{
		"https://127.0.0.1:5123",       // not plain http: nothing local serves TLS
		"http://example.com",           // not loopback
		"http://10.0.0.5:8080",         // private, still not loopback
		"http://127.0.0.1.example.com", // a name that only looks like loopback
		"ftp://127.0.0.1",
		"127.0.0.1:5123",
		"http://127.0.0.1:5123/?x=1", // /releases would be appended after the query
		"http://127.0.0.1:5123/#f",
	} {
		if _, err := loopbackBase(bad); err == nil {
			t.Errorf("%s: accepted, want refused", bad)
		}
	}
}

func TestTestSourceUnsetIsNotAnOverride(t *testing.T) {
	t.Setenv(TestSourceEnv, "")
	if _, _, ok, err := TestSource(); ok || err != nil {
		t.Fatalf("unset: ok=%v err=%v, want neither", ok, err)
	}
}

// A release build must not read the variable at all: left set on a machine
// with released binaries, it let whoever bound the loopback port first serve
// the upgrade. It refuses, loudly, rather than quietly upgrading from GitHub.
func TestTestSourceIsRefusedOutsideTestBuilds(t *testing.T) {
	t.Setenv(TestSourceEnv, "http://127.0.0.1:5123")
	_, _, ok, err := TestSource()
	if testSourceBuild {
		if !ok || err != nil {
			t.Fatalf("test build: ok=%v err=%v, want the override honoured", ok, err)
		}
		return
	}
	if ok || err == nil {
		t.Fatalf("release build: ok=%v err=%v, want a refusal", ok, err)
	}
}
