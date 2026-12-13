package upgrade

import "testing"

func TestTestSourceIsLoopbackOnly(t *testing.T) {
	t.Setenv(TestSourceEnv, "")
	if _, _, ok, err := TestSource(); ok || err != nil {
		t.Fatalf("unset: ok=%v err=%v, want neither", ok, err)
	}

	for _, good := range []string{"http://127.0.0.1:5123", "http://127.0.0.1:5123/", "http://localhost:80", "http://[::1]:9"} {
		t.Setenv(TestSourceEnv, good)
		rel, assets, ok, err := TestSource()
		if !ok || err != nil {
			t.Errorf("%s: ok=%v err=%v, want accepted", good, ok, err)
			continue
		}
		if rel[len(rel)-len("/releases"):] != "/releases" || assets[len(assets)-len("/download"):] != "/download" {
			t.Errorf("%s: releases=%q assets=%q", good, rel, assets)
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
	} {
		t.Setenv(TestSourceEnv, bad)
		if _, _, ok, err := TestSource(); ok || err == nil {
			t.Errorf("%s: ok=%v err=%v, want refused", bad, ok, err)
		}
	}
}
