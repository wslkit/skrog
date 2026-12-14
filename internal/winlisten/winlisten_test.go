package winlisten

import (
	"net/netip"
	"reflect"
	"testing"
)

func TestHolders(t *testing.T) {
	ls := []Listener{
		{Addr: netip.MustParseAddr("0.0.0.0"), Port: 8080, PID: 10, Process: "skrog.exe"},
		{Addr: netip.MustParseAddr("::"), Port: 8080, PID: 10, Process: "skrog.exe"},
		{Addr: netip.MustParseAddr("0.0.0.0"), Port: 80, PID: 4, Process: "System"},
		{Addr: netip.MustParseAddr("::"), Port: 80, PID: 4, Process: "System"},
		{Addr: netip.MustParseAddr("127.0.0.1"), Port: 5432, PID: 20, Process: "wslrelay.exe"},
		{Addr: netip.MustParseAddr("0.0.0.0"), Port: 9000, PID: 30, Process: ""},
	}
	got := Holders(ls)
	want := map[int]Holder{
		8080: {Skrog: true},
		80:   {Others: []string{"System (pid 4)"}},
		9000: {Others: []string{"unknown process (pid 30)"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Holders = %#v\nwant %#v", got, want)
	}
}

func TestIsSkrog(t *testing.T) {
	for name, want := range map[string]bool{"skrog.exe": true, "SKROGW.EXE": true, "skrogtray.exe": false, "docker.exe": false, "": false} {
		if got := (Listener{Process: name}).IsSkrog(); got != want {
			t.Errorf("IsSkrog(%q) = %v", name, got)
		}
	}
}
