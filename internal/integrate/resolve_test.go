package integrate

import (
	"strings"
	"testing"
)

func TestResolveReadsOnlyMarkedLines(t *testing.T) {
	mt, f, _ := gatedUbuntu(t)
	f.out = map[string]string{"sh": "wsl: A localhost proxy configuration was detected\r\nskrog-path:/srv/data\nskrog-path:/home/me/a b\n"}
	got, err := mt.Resolve("Ubuntu", []string{"/home/me/data", "/home/me/a b"})
	if err != nil || strings.Join(got, "|") != "/srv/data|/home/me/a b" {
		t.Errorf("Resolve = %q, %v", got, err)
	}
}

func TestResolveRefuses(t *testing.T) {
	mt, f, _ := gatedUbuntu(t)
	if _, err := mt.Resolve("Debian", []string{"/x"}); err == nil || !strings.Contains(err.Error(), "wsl-integrate") {
		t.Errorf("a distro that is not gated: %v", err)
	}
	if _, err := mt.Resolve("Ubuntu", []string{"/x\nskrog-path:/y"}); err == nil {
		t.Error("a path with a line break was accepted")
	}
	if len(f.execs) != 0 {
		t.Errorf("ran %v", f.execs)
	}
	f.out = map[string]string{"sh": "skrog-path:/a\n"}
	if _, err := mt.Resolve("Ubuntu", []string{"/a", "/b"}); err == nil {
		t.Error("one answer for two paths was accepted")
	}
}
