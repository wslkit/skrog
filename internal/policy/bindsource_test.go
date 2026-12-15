package policy

import "testing"

// bindSource must split a bind exactly as the bridge's rewrite does, so a
// rule judges the source the engine is given.
func TestBindSourceSplitsLikeTheBridge(t *testing.T) {
	for _, c := range []struct{ bind, want string }{
		{`C:\src:/app`, `C:\src`},
		{`C:\src:/app:ro`, `C:\src`},
		{`c:/src:/app:rw`, `c:/src`},
		{`/home/me:/app`, `/home/me`},
		{`/:/host`, `/`},
		{`/:/host:ro`, `/`},
		{`/:/host:rw`, `/`},
		{`/run:/r:ro`, `/run`},
		{`myvol:/data`, `myvol`},
		{`myvol:/data:ro`, `myvol`},
		{`v:/data:ro`, `v:/data`}, // a drive to the bridge too
		{`/anonymous`, ``},
		{`\\server\share:/x:ro`, `\\server\share`},
	} {
		if got := bindSource(c.bind); got != c.want {
			t.Errorf("bindSource(%q) = %q, want %q", c.bind, got, c.want)
		}
	}
}

// Every way of writing a bind of the engine's root is refused alike.
func TestEngineRootBindRefusedWithOptions(t *testing.T) {
	r := Rules{DenyEngineSocket: true}
	for _, b := range []string{"/:/host", "/:/host:ro", "/:/host:rw", "/:/host:ro,rslave", "/run:/r:ro"} {
		d := r.EvaluateCreate(map[string]any{"Image": "alpine", "HostConfig": map[string]any{"Binds": []any{b}}})
		if !d.Denied {
			t.Errorf("%s allowed under deny-engine-socket", b)
		}
	}
}
