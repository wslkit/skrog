package pipeproxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"

	"github.com/wslkit/skrog/internal/apibody"
)

// Symlinks in a distro's own paths (#656).
//
// The engine opens a source below the distro's root bind, but an absolute
// symlink on the way is followed from the ENGINE's root: ~/data -> /srv/data
// would mount the engine's /srv/data, or an empty directory made there. The
// distro is asked where the path leads before anything else looks at it, so
// the gate judges the file that is mounted: a link to the docker socket is the
// docker socket.

type distroResolver interface {
	distroResolve() func([]string) ([]string, error)
}

func distroResolveOf(c any) func([]string) ([]string, error) {
	if r, ok := c.(distroResolver); ok {
		return r.distroResolve()
	}
	return nil
}

func (c *originConn) distroResolve() func([]string) ([]string, error) { return c.resolve }

// ownPath is one of the distro's own paths in a create body, and how to
// replace it.
type ownPath struct {
	path string
	set  func(string)
	spec bool // part of a "source:target" string
}

// resolveLinks replaces the distro's own paths in a container or volume create
// with where their symlinks lead. A body it cannot read, or one that spells a
// field twice, is left for the checks that follow.
func resolveLinks(req *http.Request, resolve func([]string) ([]string, error)) error {
	if req.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(req.Body)
	req.Body.Close()
	if err != nil {
		return fmt.Errorf("read create body: %w", err)
	}
	req.Body = io.NopCloser(bytes.NewReader(raw))
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body map[string]any
	if err := dec.Decode(&body); err != nil {
		return nil
	}
	if _, bad := apibody.Ambiguous(raw); bad {
		return nil
	}

	var own []ownPath
	if isVolumeCreate(req) {
		opts, _ := apibody.Map(body, "DriverOpts")
		own = ownDevice(own, apibody.String(body, "Driver"), opts)
	} else {
		own = ownSources(body)
	}
	if len(own) == 0 {
		return nil
	}
	paths := make([]string, len(own))
	for i, o := range own {
		paths[i] = path.Clean(o.path)
	}
	real, err := resolve(paths)
	if err != nil {
		return err
	}
	changed := false
	for i, o := range own {
		if real[i] != paths[i] {
			if o.spec && strings.Contains(real[i], ":") {
				return fmt.Errorf("%s leads to %q, and a bind cannot name a path with a colon; use --mount", o.path, real[i])
			}
			o.set(real[i])
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return setBody(req, body)
}

func ownDevice(own []ownPath, driver string, opts map[string]any) []ownPath {
	if dev, ok := distroDevice(driver, opts); ok {
		own = append(own, ownPath{path: dev, set: func(p string) { apibody.SetField(opts, "device", p) }})
	}
	return own
}

// ownSources finds the distro's own paths in a container create.
func ownSources(body map[string]any) (own []ownPath) {
	hc, ok := apibody.Map(body, "HostConfig")
	if !ok {
		return nil
	}
	binds, _ := apibody.Slice(hc, "Binds")
	for i, b := range binds {
		s, _ := b.(string)
		if j := strings.Index(s, ":"); j > 0 && rewriteForDistro(s[:j]) {
			own = append(own, ownPath{path: s[:j], set: func(p string) { binds[i] = p + s[j:] }, spec: true})
		}
	}
	mounts, _ := apibody.Slice(hc, "Mounts")
	for _, m := range mounts {
		mm, ok := m.(map[string]any)
		if !ok {
			continue
		}
		switch t := apibody.String(mm, "Type"); {
		case strings.EqualFold(t, "volume"):
			driver, opts := inlineVolumeOptions(mm)
			own = ownDevice(own, driver, opts)
		case strings.EqualFold(t, "bind"):
			if s := apibody.String(mm, "Source"); rewriteForDistro(s) {
				own = append(own, ownPath{path: s, set: func(p string) { apibody.SetField(mm, "Source", p) }})
			}
		}
	}
	return own
}
