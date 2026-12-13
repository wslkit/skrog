package policy

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"

	"github.com/wslkit/skrog/internal/apibody"
	"github.com/wslkit/skrog/internal/winpath"
)

// Host access that --privileged, --cap-add and the host namespaces do not
// cover (#581).
//
// A rule set with deny-privileged, deny-added-capabilities and
// deny-host-namespaces looked closed and was not: --device /dev/sda handed a
// container the engine VM's disk, --security-opt seccomp=unconfined removed
// the syscall filter, and -v /var/run/docker.sock handed it the engine itself,
// from which it could start a privileged container directly and never meet
// this gate again. None of those fields was read.
//
// Three rules, each a fixed word rather than a language:
//
//   - deny-devices / allow-devices: Devices, DeviceCgroupRules, DeviceRequests
//   - deny-unconfined: the SecurityOpt values that turn a confinement off, and
//     MaskedPaths/ReadonlyPaths, which replace the engine's defaults
//   - deny-engine-socket: a bind or mount of the engine's socket, or of a
//     directory that holds it

// deviceUse is one device a create body asks for, named the way allow-devices
// entries are written.
type deviceUse struct {
	name string // a guest path, a CDI name (vendor/class=name), or "gpus"
	flag string // how the user asked, for the message
	rule bool   // a --device-cgroup-rule, which names no device at all
}

// gpusDevice is the allow-devices entry for `--gpus`: a device request for a
// driver other than CDI, which names a capability rather than a device.
const gpusDevice = "gpus"

// devicesOf collects every device a HostConfig asks for, from all three fields
// dockerd reads them from.
func devicesOf(hc map[string]any) []deviceUse {
	var out []deviceUse
	if devs, ok := apibody.Slice(hc, "Devices"); ok {
		for _, d := range devs {
			m, ok := d.(map[string]any)
			if !ok {
				continue
			}
			if p := strings.TrimSpace(apibody.String(m, "PathOnHost")); p != "" {
				out = append(out, deviceUse{name: p, flag: "--device " + p})
			}
		}
	}
	rules, _ := apibody.Field(hc, "DeviceCgroupRules")
	for _, r := range stringsOf(rules) {
		out = append(out, deviceUse{name: r, flag: "--device-cgroup-rule '" + r + "'", rule: true})
	}
	if reqs, ok := apibody.Slice(hc, "DeviceRequests"); ok {
		for _, q := range reqs {
			m, ok := q.(map[string]any)
			if !ok {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(apibody.String(m, "Driver")), "cdi") {
				ids, _ := apibody.Field(m, "DeviceIDs")
				for _, id := range stringsOf(ids) {
					out = append(out, deviceUse{name: id, flag: "--device " + id})
				}
				continue
			}
			// Any other driver, the default one included, is what `--gpus`
			// sends: it names a capability, and the engine picks the devices.
			out = append(out, deviceUse{name: gpusDevice, flag: "--gpus"})
		}
	}
	return out
}

// isDevicePath tells a guest path from a CDI name or the gpus keyword.
func isDevicePath(s string) bool { return strings.HasPrefix(s, "/") }

// deviceAllowed reports whether a device, or an allow-devices entry being
// merged, is permitted by a list of allow-devices entries:
//
//   - a path permits itself and anything under it: /dev/dri permits
//     /dev/dri/renderD128. Compared after resolving . and .., and case
//     sensitively, because these are Linux paths.
//   - a CDI name (nvidia.com/gpu=all) permits exactly that name, and a CDI
//     kind (nvidia.com/gpu) every name of that kind.
//   - gpus permits `--gpus`.
func deviceAllowed(name string, allowed []string) bool {
	name = strings.TrimSpace(name)
	for _, a := range allowed {
		a = strings.TrimSpace(a)
		switch {
		case a == "":
			continue
		case isDevicePath(name) || isDevicePath(a):
			if !isDevicePath(name) || !isDevicePath(a) {
				continue
			}
			n, root := path.Clean(name), path.Clean(a)
			if n == root || root == "/" || strings.HasPrefix(n, root+"/") {
				return true
			}
		case strings.EqualFold(name, a):
			return true
		case !strings.Contains(a, "=") && !strings.EqualFold(a, gpusDevice):
			// A CDI kind: every name of it.
			if strings.HasPrefix(strings.ToLower(name), strings.ToLower(a)+"=") {
				return true
			}
		}
	}
	return false
}

// judgeDevices applies deny-devices and allow-devices.
func (r Rules) judgeDevices(hc map[string]any) (Decision, bool) {
	if !r.DenyDevices && len(r.AllowDevices) == 0 {
		return Allow, false
	}
	for _, d := range devicesOf(hc) {
		switch {
		case r.DenyDevices:
			return deny("deny-devices",
				"policy denies devices (%s): a device is host hardware the container reaches directly", d.flag), true
		case d.rule:
			// A cgroup rule grants device NUMBERS, including devices that do
			// not exist yet, so no list of device names can permit it.
			return deny("allow-devices",
				"policy does not allow %s while allow-devices is set: it grants whole classes of "+
					"devices, which no allowed device can stand for (allowed: %s)",
				d.flag, strings.Join(r.AllowDevices, ", ")), true
		case !deviceAllowed(d.name, r.AllowDevices):
			return deny("allow-devices",
				"policy does not allow the device %s (%s; allowed: %s)",
				d.name, d.flag, strings.Join(r.AllowDevices, ", ")), true
		}
	}
	return Allow, false
}

// judgeUnconfined applies deny-unconfined.
func (r Rules) judgeUnconfined(hc map[string]any) (Decision, bool) {
	if !r.DenyUnconfined {
		return Allow, false
	}
	opts, _ := apibody.Field(hc, "SecurityOpt")
	for _, o := range stringsOf(opts) {
		if why := unconfining(o); why != "" {
			return deny("deny-unconfined", "policy denies --security-opt %s: %s", shortOpt(o), why), true
		}
	}
	// The API takes the masked and read-only path lists directly, and a list
	// that is present REPLACES the engine's defaults: [] unmasks /proc/kcore,
	// /sys/firmware and the rest, which is systempaths=unconfined by another
	// name. The docker CLI never sends these, so refusing them costs nothing
	// a person typed.
	for _, field := range []string{"MaskedPaths", "ReadonlyPaths"} {
		if v, ok := apibody.Field(hc, field); ok && v != nil {
			return deny("deny-unconfined",
				"policy denies setting %s: it replaces the engine's protected paths "+
					"rather than adding to them", field), true
		}
	}
	return Allow, false
}

// unconfining says why a --security-opt value turns a confinement off, or ""
// when it does not.
func unconfining(opt string) string {
	// key=value, or the legacy key:value the daemon still accepts.
	key, value, found := strings.Cut(opt, "=")
	if !found {
		key, value, found = strings.Cut(opt, ":")
	}
	if !found {
		return ""
	}
	key = strings.ToLower(strings.TrimSpace(key))
	v := strings.ToLower(strings.TrimSpace(value))
	switch key {
	case "seccomp":
		if v == "unconfined" {
			return "it removes the syscall filter"
		}
		// The CLI reads a profile file and sends its contents. A profile
		// whose default is to allow is unconfined with extra steps; anything
		// stricter is the user's business, and judging it would be a rule
		// language.
		var profile struct {
			DefaultAction string `json:"defaultAction"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(value)), &profile) == nil {
			switch strings.ToUpper(profile.DefaultAction) {
			case "SCMP_ACT_ALLOW", "SCMP_ACT_LOG":
				return "its seccomp profile allows every syscall it does not list"
			}
		}
	case "apparmor":
		if v == "unconfined" {
			return "it removes the AppArmor profile"
		}
	case "systempaths":
		if v == "unconfined" {
			return "it makes /proc and /sys writable and unmasks them"
		}
	case "label":
		if v == "disable" {
			return "it turns off SELinux labelling"
		}
	}
	return ""
}

// shortOpt keeps a message readable when the value is a whole seccomp profile.
func shortOpt(o string) string {
	if len(o) > 40 {
		return o[:37] + "..."
	}
	return o
}

// engineSocketPaths are the sockets that ARE the engine, in the engine distro:
// dockerd's API socket and containerd's, under both /run and its /var/run
// alias. A container holding any of them can start a privileged container
// directly, which this gate never sees.
var engineSocketPaths = []string{
	"/run/docker.sock",
	"/var/run/docker.sock",
	"/run/docker/containerd/containerd.sock",
	"/var/run/docker/containerd/containerd.sock",
	"/run/containerd/containerd.sock",
	"/var/run/containerd/containerd.sock",
}

// sharedWSLDir is where `skrog wsl-integrate` puts a copy of the socket for
// other distros (/mnt/wsl/<distro>/docker.sock). WSL shares it across every
// distro, so the engine distro sees it too.
const sharedWSLDir = "/mnt/wsl"

// procPaths reach every process's view of the filesystem: /proc/<pid>/root
// is the engine distro's root, with the engine socket under it, and runc
// follows that link when it mounts. /dev/fd and /dev/std* are links into
// /proc/self (#647).
var procPaths = []string{"/proc", "/dev/fd", "/dev/stdin", "/dev/stdout", "/dev/stderr"}

// reachesEngineSocket reports whether a guest path is an engine socket or a
// directory holding one. Mounting /run hands over /run/docker.sock as surely
// as mounting the socket does, and mounting / hands over everything. So does
// anything under /proc, through /proc/<pid>/root.
//
// The judgement is on the path as written, cleaned but not resolved: a
// symlink planted elsewhere in the engine distro by an earlier container with
// a writable bind is not followed. allow-bind-sources, which refuses engine
// paths outright, closes that.
func reachesEngineSocket(guest string) bool {
	if guest == "" || !strings.HasPrefix(guest, "/") {
		return false
	}
	// Every prefix of the path as written, not only the cleaned whole:
	// "/dev/fd/../root" cleans to "/dev/root", but the kernel follows
	// /dev/fd into /proc/self before it applies the "..".
	if throughProc(guest) {
		return true
	}
	p := path.Clean(guest)
	for _, s := range engineSocketPaths {
		if p == s || p == "/" || strings.HasPrefix(s, p+"/") {
			return true
		}
	}
	return p == sharedWSLDir || strings.HasPrefix(p, sharedWSLDir+"/") ||
		strings.HasPrefix(sharedWSLDir, p+"/")
}

// guestPath is where a bind source lands in the engine: what the bridge's
// rewrite will turn it into. A named pipe maps to the engine socket (#164),
// which is the case this rule most needs to see.
func guestPath(src string) string {
	g, err := winpath.ToWSL(strings.TrimSpace(src))
	if err != nil {
		// A UNC path: the bridge refuses it before the engine sees it.
		return ""
	}
	return g
}

// judgeEngineSocket applies deny-engine-socket to binds, mounts, and volumes
// a mount creates inline.
func (r Rules) judgeEngineSocket(hc map[string]any) (Decision, bool) {
	if !r.DenyEngineSocket {
		return Allow, false
	}
	for _, src := range bindSources(hc) {
		if reachesEngineSocket(guestPath(src)) {
			return deny("deny-engine-socket",
				"policy denies mounting %s: it reaches the engine's socket, and a container "+
					"holding that can start any container it likes", src), true
		}
	}
	for _, v := range inlineVolumes(hc) {
		if reachesEngineSocket(v.device) {
			return deny("deny-engine-socket",
				"policy denies a volume on %s: it reaches the engine's socket", v.device), true
		}
	}
	return Allow, false
}

// inlineVolume is a volume a container create makes for itself:
//
//	--mount type=volume,src=v,dst=/d,volume-opt=type=none,volume-opt=o=bind,volume-opt=device=/run
//
// dockerd creates v with those options when it does not exist, so it is a
// POST /volumes/create inside a container create, and the rules that judge one
// must judge the other.
type inlineVolume struct {
	driver string
	opts   map[string]any
	device string
}

func inlineVolumes(hc map[string]any) []inlineVolume {
	var out []inlineVolume
	mounts, _ := apibody.Slice(hc, "Mounts")
	for _, m := range mounts {
		mm, ok := m.(map[string]any)
		if !ok || !strings.EqualFold(apibody.String(mm, "Type"), "volume") {
			continue
		}
		vo, _ := apibody.Map(mm, "VolumeOptions")
		dc, _ := apibody.Map(vo, "DriverConfig")
		opts, _ := apibody.Map(dc, "Options")
		if len(opts) == 0 && apibody.String(dc, "Name") == "" {
			continue
		}
		out = append(out, inlineVolume{
			driver: apibody.String(dc, "Name"),
			opts:   opts,
			device: strings.TrimSpace(apibody.String(opts, "device")),
		})
	}
	return out
}

// judgeInlineVolumes applies allow-bind-sources to volumes a mount creates,
// exactly as DenyVolumeCreate does to `docker volume create` (#419): the same
// options, arriving on a different endpoint.
func (r Rules) judgeInlineVolumes(hc map[string]any) (Decision, bool) {
	if len(r.AllowBindSources) == 0 {
		return Allow, false
	}
	for _, v := range inlineVolumes(hc) {
		body := map[string]any{"Driver": v.driver, "DriverOpts": v.opts}
		if reason, denied := r.DenyVolumeCreate(body); denied {
			return Decision{Denied: true, Rule: "allow-bind-sources", Reason: reason}, true
		}
	}
	return Allow, false
}

// DescribeDevices is the `policy show` line for the device rules.
func DescribeDevices(r Rules) string {
	switch {
	case r.DenyDevices:
		return "deny every --device, --device-cgroup-rule and --gpus"
	case len(r.AllowDevices) > 0:
		return fmt.Sprintf("devices only: %s", strings.Join(r.AllowDevices, ", "))
	}
	return ""
}

// throughProc reports whether any prefix of guest, as written, is one of
// procPaths or lies under one.
func throughProc(guest string) bool {
	prefix := ""
	for _, seg := range strings.Split(guest, "/") {
		if seg == "" {
			continue
		}
		prefix = path.Clean(prefix + "/" + seg)
		for _, s := range procPaths {
			if prefix == s || strings.HasPrefix(prefix, s+"/") {
				return true
			}
		}
	}
	return false
}
