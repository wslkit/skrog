package policy

import (
	"reflect"
	"strings"
	"testing"
)

func judgeAll(t *testing.T, r Rules, wantRule string, denied, allowed []string) {
	t.Helper()
	for _, body := range denied {
		d := r.EvaluateCreate(create(t, body))
		if !d.Denied {
			t.Errorf("should be denied by %s: %s", wantRule, body)
			continue
		}
		if d.Rule != wantRule {
			t.Errorf("%s was denied by %s, want %s (%s)", body, d.Rule, wantRule, d.Reason)
		}
	}
	for _, body := range allowed {
		if d := r.EvaluateCreate(create(t, body)); d.Denied {
			t.Errorf("should pass: %s\n  denied by %s: %s", body, d.Rule, d.Reason)
		}
	}
}

func TestDenyDevices(t *testing.T) {
	judgeAll(t, Rules{DenyDevices: true}, "deny-devices",
		[]string{
			`{"HostConfig":{"Devices":[{"PathOnHost":"/dev/sda","PathInContainer":"/dev/sda","CgroupPermissions":"rwm"}]}}`,
			`{"hostconfig":{"devices":[{"pathonhost":"/dev/sda"}]}}`, // dockerd ignores key case
			`{"HostConfig":{"DeviceCgroupRules":["b *:* rwm"]}}`,
			`{"HostConfig":{"DeviceRequests":[{"Driver":"","Count":-1,"Capabilities":[["gpu"]]}]}}`,
			`{"HostConfig":{"DeviceRequests":[{"Driver":"cdi","DeviceIDs":["vendor.com/x=y"]}]}}`,
		},
		[]string{
			`{"HostConfig":{"Devices":[],"DeviceCgroupRules":null,"DeviceRequests":null}}`,
			`{"Image":"ubuntu"}`,
		})
}

func TestAllowDevices(t *testing.T) {
	r := Rules{AllowDevices: []string{"/dev/dri", "skrog.dev/gpu", "nvidia.com/gpu=all", "gpus"}}
	judgeAll(t, r, "allow-devices",
		[]string{
			`{"HostConfig":{"Devices":[{"PathOnHost":"/dev/sda"}]}}`,
			`{"HostConfig":{"Devices":[{"PathOnHost":"/dev/dri/../sda"}]}}`, // resolved before comparing
			`{"HostConfig":{"Devices":[{"PathOnHost":"/dev/drix"}]}}`,       // a boundary, not a prefix
			`{"HostConfig":{"Devices":[{"PathOnHost":"/dev/dri/card0"},{"PathOnHost":"/dev/kvm"}]}}`,
			`{"HostConfig":{"DeviceCgroupRules":["c 226:* rwm"]}}`, // never permitted by a list of devices
			`{"HostConfig":{"DeviceRequests":[{"Driver":"cdi","DeviceIDs":["nvidia.com/gpu=0"]}]}}`,
			`{"HostConfig":{"DeviceRequests":[{"Driver":"cdi","DeviceIDs":["amd.com/gpu=all"]}]}}`,
		},
		[]string{
			`{"HostConfig":{"Devices":[{"PathOnHost":"/dev/dri/renderD128"}]}}`,
			`{"HostConfig":{"DeviceRequests":[{"Driver":"cdi","DeviceIDs":["skrog.dev/gpu=all","nvidia.com/gpu=all"]}]}}`,
			`{"HostConfig":{"DeviceRequests":[{"Driver":"","Count":-1,"Capabilities":[["gpu"]]}]}}`,
			`{"HostConfig":{"DeviceRequests":[{"Driver":"nvidia","Count":-1,"Capabilities":[["gpu"]]}]}}`,
			`{"Image":"ubuntu"}`,
		})

	// Without gpus in the list, --gpus is refused like any other device.
	only := Rules{AllowDevices: []string{"skrog.dev/gpu"}}
	if d := only.EvaluateCreate(create(t, `{"HostConfig":{"DeviceRequests":[{"Count":-1,"Capabilities":[["gpu"]]}]}}`)); !d.Denied ||
		!strings.Contains(d.Reason, "--gpus") {
		t.Errorf("--gpus should be refused and named, got %+v", d)
	}
}

func TestDenyUnconfined(t *testing.T) {
	judgeAll(t, Rules{DenyUnconfined: true}, "deny-unconfined",
		[]string{
			`{"HostConfig":{"SecurityOpt":["seccomp=unconfined"]}}`,
			`{"HostConfig":{"SecurityOpt":["seccomp:unconfined"]}}`, // legacy separator
			`{"HostConfig":{"SecurityOpt":["apparmor=unconfined"]}}`,
			`{"HostConfig":{"SecurityOpt":["systempaths=unconfined"]}}`,
			`{"HostConfig":{"SecurityOpt":["label=disable"]}}`,
			`{"HostConfig":{"SecurityOpt":["label:disable"]}}`,
			`{"HostConfig":{"SecurityOpt":["no-new-privileges","SECCOMP=Unconfined"]}}`,
			`{"HostConfig":{"SecurityOpt":["seccomp={\"defaultAction\":\"SCMP_ACT_ALLOW\",\"syscalls\":[]}"]}}`,
			`{"HostConfig":{"MaskedPaths":[]}}`,
			`{"HostConfig":{"ReadonlyPaths":[]}}`,
			`{"hostconfig":{"securityopt":["seccomp=unconfined"]}}`,
		},
		[]string{
			`{"HostConfig":{"SecurityOpt":["no-new-privileges"]}}`,
			`{"HostConfig":{"SecurityOpt":["no-new-privileges:true"]}}`,
			`{"HostConfig":{"SecurityOpt":["apparmor=docker-default"]}}`,
			`{"HostConfig":{"SecurityOpt":["label=type:svirt_lxc_net_t"]}}`,
			`{"HostConfig":{"SecurityOpt":["seccomp={\"defaultAction\":\"SCMP_ACT_ERRNO\"}"]}}`,
			`{"HostConfig":{"MaskedPaths":null,"ReadonlyPaths":null}}`,
		})
}

func TestDenyEngineSocket(t *testing.T) {
	judgeAll(t, Rules{DenyEngineSocket: true}, "deny-engine-socket",
		[]string{
			`{"HostConfig":{"Binds":["/var/run/docker.sock:/var/run/docker.sock"]}}`,
			`{"HostConfig":{"Binds":["/run/docker.sock:/s:ro"]}}`,
			`{"HostConfig":{"Binds":["/run:/r"]}}`,
			`{"HostConfig":{"Binds":["/var/run/:/r"]}}`,
			`{"HostConfig":{"Binds":["/:/host"]}}`,
			`{"HostConfig":{"Binds":["/var/run/docker/containerd/containerd.sock:/c"]}}`,
			`{"HostConfig":{"Binds":["/run/containerd:/c"]}}`,
			`{"HostConfig":{"Binds":["/mnt/wsl/skrog-engine/docker.sock:/s"]}}`,
			`{"HostConfig":{"Binds":["/mnt:/m"]}}`,
			`{"HostConfig":{"Binds":["/srv/../run/docker.sock:/s"]}}`,
			// /proc/<pid>/root is the engine distro's root, socket included.
			`{"HostConfig":{"Binds":["/proc/1/root:/host"]}}`,
			`{"HostConfig":{"Binds":["/proc/self/root/run:/r"]}}`,
			`{"HostConfig":{"Binds":["/proc:/hostproc"]}}`,
			`{"HostConfig":{"Binds":["/proc/1/cwd:/c"]}}`,
			`{"HostConfig":{"Binds":["/dev/fd/../root:/h"]}}`,
			`{"HostConfig":{"Mounts":[{"Type":"bind","Source":"/proc/1/root","Target":"/h"}]}}`,
			// A named pipe is the engine socket once the bridge rewrites it (#164).
			`{"HostConfig":{"Binds":["//./pipe/docker_engine:/var/run/docker.sock"]}}`,
			`{"HostConfig":{"Binds":["\\\\.\\pipe\\skrog_engine:/var/run/docker.sock"]}}`,
			`{"HostConfig":{"Mounts":[{"Type":"bind","Source":"/var/run/docker.sock","Target":"/s"}]}}`,
			`{"HostConfig":{"Mounts":[{"Type":"npipe","Source":"\\\\.\\pipe\\docker_engine","Target":"/s"}]}}`,
			`{"hostconfig":{"mounts":[{"type":"bind","source":"/run","target":"/r"}]}}`,
			// A volume the mount creates for itself, bound to /run.
			`{"HostConfig":{"Mounts":[{"Type":"volume","Source":"v","Target":"/d","VolumeOptions":{"DriverConfig":{"Name":"local","Options":{"type":"none","o":"bind","device":"/run"}}}}]}}`,
		},
		[]string{
			`{"HostConfig":{"Binds":["C:\\work:/w","/mnt/c/work:/w2","data:/data","/var/lib/x:/x","/runner:/r","/mnt/wslg:/g"]}}`,
			`{"HostConfig":{"Mounts":[{"Type":"volume","Source":"data","Target":"/d"},{"Type":"tmpfs","Target":"/t"}]}}`,
		})
}

func TestDenyEngineSocketJudgesVolumeCreate(t *testing.T) {
	r := Rules{DenyEngineSocket: true}
	for _, dev := range []string{"/run", "/var/run/docker.sock", "/", "/proc/1/root"} {
		body := map[string]any{"Driver": "local", "DriverOpts": map[string]any{"type": "none", "o": "bind", "device": dev}}
		if _, denied := r.DenyVolumeCreate(body); !denied {
			t.Errorf("a volume on %s should be denied", dev)
		}
	}
	ok := map[string]any{"Driver": "local", "DriverOpts": map[string]any{"type": "none", "o": "bind", "device": "/mnt/c/work"}}
	if reason, denied := r.DenyVolumeCreate(ok); denied {
		t.Errorf("a volume on /mnt/c/work should pass: %s", reason)
	}
}

// --mount type=volume can carry the same driver options as docker volume
// create, and dockerd creates the volume from them. allow-bind-sources judged
// the endpoint but not the mount (#581).
func TestAllowBindSourcesJudgesInlineVolumes(t *testing.T) {
	r := Rules{AllowBindSources: []string{`C:\work`}}
	mount := func(device string) string {
		return `{"HostConfig":{"Mounts":[{"Type":"volume","Source":"v","Target":"/d","VolumeOptions":` +
			`{"DriverConfig":{"Options":{"type":"none","o":"bind","device":"` + device + `"}}}}]}}`
	}
	judgeAll(t, r, "allow-bind-sources",
		[]string{mount("/mnt/c/secrets"), mount("/etc")},
		[]string{mount("/mnt/c/work/proj"), `{"HostConfig":{"Mounts":[{"Type":"volume","Source":"data","Target":"/d"}]}}`})
}

// The mount's Type and Source were read by exact key, so a body spelling them
// in lower case, which dockerd accepts, was never judged as a bind (#581).
func TestAllowBindSourcesReadsMountKeysAsDockerdDoes(t *testing.T) {
	judgeAll(t, Rules{AllowBindSources: []string{`C:\work`}}, "allow-bind-sources",
		[]string{`{"HostConfig":{"Mounts":[{"type":"bind","source":"D:\\secrets","target":"/s"}]}}`},
		[]string{`{"HostConfig":{"Mounts":[{"type":"bind","source":"C:\\work\\p","target":"/s"}]}}`})
}

func TestMergeKeepsTheMachineDeviceRules(t *testing.T) {
	machine := Rules{AllowDevices: []string{"skrog.dev/gpu"}}
	for _, tc := range []struct {
		user []string
		want []string
	}{
		{nil, []string{"skrog.dev/gpu"}},
		{[]string{"skrog.dev/gpu=all"}, []string{"skrog.dev/gpu=all"}}, // narrower: kept
		{[]string{"nvidia.com/gpu=all"}, []string{"skrog.dev/gpu"}},    // outside: machine's list
		{[]string{"/dev", "gpus"}, []string{"skrog.dev/gpu"}},
	} {
		got := Merge(machine, Rules{AllowDevices: tc.user}).AllowDevices
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("user %v: merged allow-devices = %v, want %v", tc.user, got, tc.want)
		}
	}
	// A path entry is narrowed by path: /dev/dri/card0 is under /dev/dri.
	if got := Merge(Rules{AllowDevices: []string{"/dev/dri"}}, Rules{AllowDevices: []string{"/dev/dri/card0", "/dev"}}).AllowDevices; !reflect.DeepEqual(got, []string{"/dev/dri/card0"}) {
		t.Errorf("merged = %v, want [/dev/dri/card0]", got)
	}
}

// fullRules sets every field of Rules to something non-zero, by reflection, so
// a rule added later is covered without anyone remembering to add it here.
func fullRules(t *testing.T) Rules {
	t.Helper()
	var r Rules
	v := reflect.ValueOf(&r).Elem()
	for i := 0; i < v.NumField(); i++ {
		f := v.Field(i)
		switch f.Kind() {
		case reflect.Bool:
			f.SetBool(true)
		case reflect.Slice:
			f.Set(reflect.ValueOf([]string{"x"}))
		default:
			t.Fatalf("Rules.%s is a %s; teach fullRules about it", v.Type().Field(i).Name, f.Kind())
		}
	}
	return r
}

// Every rule must count towards Empty, or a file setting only that rule would
// be reported as "no policy" and skipped by EvaluateCreate's early return.
func TestEveryRuleMakesTheSetNonEmpty(t *testing.T) {
	full := fullRules(t)
	typ := reflect.TypeOf(full)
	for i := 0; i < typ.NumField(); i++ {
		var only Rules
		reflect.ValueOf(&only).Elem().Field(i).Set(reflect.ValueOf(full).Field(i))
		if only.Empty() {
			t.Errorf("a rule set with only %s is Empty()", typ.Field(i).Name)
		}
	}
}

// Merge lists its fields by hand, so a rule added to Rules and not to Merge
// would be dropped from the machine layer without a word.
func TestMergeCarriesEveryMachineRule(t *testing.T) {
	machine := fullRules(t)
	if got := Merge(machine, Rules{}); !reflect.DeepEqual(got, machine) {
		t.Errorf("Merge(machine, empty) lost a rule:\n got  %+v\n want %+v", got, machine)
	}
}
