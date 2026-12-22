package pipeproxy

import (
	"path"
	"strings"

	"github.com/wslkit/skrog/internal/apibody"
)

// Bind mounts from an integrated WSL distro (#656).
//
// `docker run -v ~/proj:/src` typed in Ubuntu names /home/me/proj in UBUNTU,
// but dockerd resolves it in the engine distro, where it does not exist, and
// silently mounts an empty directory it creates there. For a connection that
// came from a distro, the supervisor therefore makes that distro's root
// visible to the engine under /mnt/wsl (Server.DistroRoot) and the source is
// rewritten to it.
//
// Not every absolute path means the distro's own file:
//
//   - /mnt/...: the Windows drives (/mnt/c), the shared /mnt/wsl and WSLg's
//     /mnt/wslg are the same in every distro, engine included.
//   - /dev, /proc, /sys: a container asking for these wants the engine's
//     kernel objects; the distro's are the same kernel's anyway.
//   - /var/run/docker.sock and /run/docker.sock: the docker socket, which
//     the user means as the engine's (Testcontainers' Ryuk, CI agents).
//     Docker Desktop reads it the same way.
//
// Everything else is the distro's file.
func rewriteForDistro(src string) bool {
	if !strings.HasPrefix(src, "/") {
		return false
	}
	p := path.Clean(src)
	switch p {
	case "/var/run/docker.sock", "/run/docker.sock":
		return false
	}
	for _, kept := range []string{"/mnt", "/dev", "/proc", "/sys"} {
		if p == kept || strings.HasPrefix(p, kept+"/") {
			return false
		}
	}
	return true
}

// underRoot places src inside root. Cleaning first keeps a "/.." in the
// source from climbing out of the distro's root.
func underRoot(root, src string) string {
	return strings.TrimSuffix(root, "/") + path.Clean(src)
}

// distroRooter is a client connection that can say where its distro's root
// is visible to the engine. The function is called only when a path needs it,
// because answering may mean making the mount.
type distroRooter interface {
	distroRoot() func() (string, error)
}

func distroRootOf(c any) func() (string, error) {
	if r, ok := c.(distroRooter); ok {
		return r.distroRoot()
	}
	return nil
}

func (c *originConn) distroRoot() func() (string, error) { return c.root }

// distroBind rewrites the source of an already Windows-translated bind spec
// for a connection from a distro. root is nil for a connection from Windows.
func distroBind(spec string, root func() (string, error)) (string, error) {
	if root == nil || !strings.HasPrefix(spec, "/") {
		return spec, nil // Windows client, or a named volume
	}
	i := strings.Index(spec, ":")
	if i < 0 {
		return spec, nil // an anonymous volume: "/data" has no source
	}
	src := spec[:i]
	if !rewriteForDistro(src) {
		return spec, nil
	}
	r, err := root()
	if err != nil {
		return "", err
	}
	return underRoot(r, src) + spec[i:], nil
}

// A local volume can be a bind mount too:
//
//	docker volume create -o type=none -o o=bind -o device=/home/me/data v
//
// or the same options inline in a create's Mounts, or driver_opts in a compose
// file. Its device is a path like any bind source. Unlike a bind, the volume
// keeps the path it was created with, so what is stored is the path the engine
// can open.

// distroDevice returns a volume's device when it is a bind of the distro's own
// path. Only "bind" makes the device a path here: a cifs device is
// //server/share, and an nfs one means nothing to this machine.
func distroDevice(driver string, opts map[string]any) (string, bool) {
	if driver != "" && driver != "local" {
		return "", false // another driver's options are its own vocabulary
	}
	dev := apibody.String(opts, "device")
	if !rewriteForDistro(dev) {
		return "", false
	}
	for _, o := range strings.Split(apibody.String(opts, "o"), ",") {
		if o == "bind" || o == "rbind" {
			return dev, true
		}
	}
	return "", false
}

// mapDistroDevice replaces a volume's device with to(device) when it is a bind
// of the distro's own path, reporting whether it did.
func mapDistroDevice(driver string, opts map[string]any, to func(string) (string, error)) (bool, error) {
	dev, ok := distroDevice(driver, opts)
	if !ok {
		return false, nil
	}
	next, err := to(dev)
	if err != nil {
		return false, err
	}
	apibody.SetField(opts, "device", next)
	return true, nil
}

// inlineVolumeOptions returns the driver and options of the volume a mount
// makes for itself (--mount type=volume,volume-opt=...).
func inlineVolumeOptions(mount map[string]any) (driver string, opts map[string]any) {
	vo, _ := apibody.Map(mount, "VolumeOptions")
	dc, _ := apibody.Map(vo, "DriverConfig")
	opts, _ = apibody.Map(dc, "Options")
	return apibody.String(dc, "Name"), opts
}

// intoRoot returns the mapping from a distro's path to where the engine sees
// it, asking for the root only when it is used.
func intoRoot(root func() (string, error)) func(string) (string, error) {
	return func(p string) (string, error) {
		r, err := root()
		if err != nil {
			return "", err
		}
		return underRoot(r, p), nil
	}
}

// intoUNC is the same for the path the gate judges.
func intoUNC(distro string) func(string) (string, error) {
	return func(p string) (string, error) { return distroUNC(distro, p), nil }
}

// distroUNC is the Windows spelling of a distro's own file, the form the
// admission gate judges (#656). Policy rules are written in Windows paths as
// the user typed them, and from Windows this file is
// \\wsl.localhost\<distro>\home\me\proj. Judging "/home/me/proj" as typed
// would be wrong both ways: a rule naming the engine's paths would match a
// different file, and "/" from a distro -- that distro's root, which holds no
// engine socket -- would be refused as the engine's.
func distroUNC(distro, src string) string {
	return `\\wsl.localhost\` + distro + strings.ReplaceAll(path.Clean(src), "/", `\`)
}

// gateView rewrites a decoded create body's bind sources and volume devices
// that are the distro's own into their UNC spelling, for the gate to judge. The body must
// be a private copy: it is not what the engine is sent.
func gateView(body map[string]any, distro string) {
	hc, ok := apibody.Map(body, "HostConfig")
	if !ok {
		return
	}
	if binds, ok := apibody.Slice(hc, "Binds"); ok {
		for i, b := range binds {
			s, ok := b.(string)
			if !ok || !strings.HasPrefix(s, "/") {
				continue
			}
			if j := strings.Index(s, ":"); j > 0 && rewriteForDistro(s[:j]) {
				binds[i] = distroUNC(distro, s[:j]) + s[j:]
			}
		}
	}
	if mounts, ok := apibody.Slice(hc, "Mounts"); ok {
		for _, m := range mounts {
			mm, ok := m.(map[string]any)
			if !ok {
				continue
			}
			t := apibody.String(mm, "Type")
			if strings.EqualFold(t, "volume") {
				driver, opts := inlineVolumeOptions(mm)
				mapDistroDevice(driver, opts, intoUNC(distro)) // cannot fail
				continue
			}
			if !strings.EqualFold(t, "bind") {
				continue
			}
			if s := apibody.String(mm, "Source"); rewriteForDistro(s) {
				apibody.SetField(mm, "Source", distroUNC(distro, s))
			}
		}
	}
}
