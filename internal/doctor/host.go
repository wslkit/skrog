package doctor

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/wslkit/skrog/internal/config"
	"github.com/wslkit/skrog/internal/dockercli"
	"github.com/wslkit/skrog/internal/dockerctx"
	"github.com/wslkit/skrog/internal/hooks"
	"github.com/wslkit/skrog/internal/integrate"
	"github.com/wslkit/skrog/internal/pipeproxy"
	"github.com/wslkit/skrog/internal/procnet"
	"github.com/wslkit/skrog/internal/provision"
	"github.com/wslkit/skrog/internal/regcache"
	"github.com/wslkit/skrog/internal/remote"
	"github.com/wslkit/skrog/internal/runner"
	"github.com/wslkit/skrog/internal/supervise"
	"github.com/wslkit/skrog/internal/version"
	"github.com/wslkit/skrog/internal/vpnfingerprint"
	"github.com/wslkit/skrog/internal/winlisten"
	"github.com/wslkit/skrog/internal/winproxy"
	"github.com/wslkit/skrog/internal/wsl"
	"github.com/wslkit/skrog/internal/wslconfig"
)

// Facts is everything the checks read, gathered once from the machine. Checks
// are pure functions of a Facts value, so a test builds the struct by hand and
// never touches WSL, PATH, the registry, or an engine.
type Facts struct {
	// StateDir is Skrog's resolved state directory.
	StateDir string
	// AppVersion is Skrog's own build version.
	AppVersion string

	// WSL is the host's WSL status. WSLErr is set when querying it failed.
	WSL    wsl.Status
	WSLErr string

	// WSLFastPath reports whether the COM fast path to wslservice is in use,
	// and why not when it is not (#356). A machine that has silently fallen
	// back to spawning wsl.exe is not broken, only slower -- which is exactly
	// the kind of thing that goes unnoticed until someone profiles it.
	WSLFastPath    bool
	WSLFastPathWhy string

	// Report is the `skrog version` picture: docker binaries on PATH, active
	// context, negotiated API version, and the install manifest. Never nil after
	// Gather.
	Report *version.Report

	// EngineReachable is true when the engine answers in its distro. EngineIdle
	// is true when it is down by design (idle timeout), which is healthy.
	EngineReachable bool
	EngineIdle      bool
	// Desired is the supervisor's desired engine state ("running"/"stopped").
	Desired string
	// SupervisorHeld is true when the single-instance lock is held, i.e. a
	// supervisor is running.
	SupervisorHeld bool
	// StartFailure is the supervisor's record of failing engine starts (#609),
	// nil when starts are not failing.
	StartFailure *supervise.StartFailure

	// ServedEndpoint is the DOCKER_HOST the running supervisor actually bound,
	// and ActiveEndpoint is the one the active docker context points at. Both
	// are empty when there is nothing to ask — no supervisor, no context, or no
	// docker CLI to ask with.
	//
	// They exist so checks can compare endpoints rather than context names:
	// when Skrog takes the default pipe, the stock `default` context already
	// reaches it, and a name comparison calls that a misconfiguration (#283).
	ServedEndpoint string
	ActiveEndpoint string

	// CredHelpers are the docker credential helpers the CLI config references,
	// each annotated with whether its binary resolves on PATH.
	CredHelpers []CredHelper

	// Disk describes free space on the volume holding the engine's data.
	Disk DiskInfo
	// OtherEngines are the local engines besides the one being examined (#539):
	// the default engine when this is a named one, and every named engine. Each
	// is a VHDX that grows on its own, so the free-space floor has to be judged
	// against all of them -- a drive that is fine for one engine can be full
	// with five.
	OtherEngines []EngineDisk
	// DiskWarnBelow is the configured free-space floor (`disk.warn-below`,
	// #145) in bytes; 0 means checkDisk's built-in default.
	DiskWarnBelow uint64

	// SSHAgent is how `docker build --ssh default` would find an agent (#391).
	SSHAgent SSHAgentInfo

	// MultiArch is whether the default buildx driver can cross-build (#384).
	MultiArch MultiArchInfo

	// EmulationPlatforms is the `emulation.platforms` setting verbatim (#462).
	// Empty is the default and means nothing was asked for.
	//
	// Kept beside MultiArch rather than folded into it because the two ask
	// different questions of the same table: MultiArch reports what the machine
	// CAN do, this reports whether what the user ASKED FOR actually happened.
	// Registration can fail after a successful-looking `config set` (#480), and
	// only the second question catches that.
	EmulationPlatforms string

	// DistroFiles are the containers and volumes that use a WSL distro's files
	// (#656), and WSLDistros the installed distros, listed only when one of them
	// cannot be seen. DistroFilesRead is false when the engine was not asked.
	DistroFiles     []integrate.Use
	DistroFilesRead bool
	WSLDistros      []string

	// DockerNetworks are the engine networks' IPv4 subnets, and HostRoutes
	// the IPv4 routes on Windows, for the subnet-overlap check (#540).
	DockerNetworks []DockerNetwork
	HostRoutes     []HostRoute
	// HostRoutesRead is whether Windows' routes were read at all. Without
	// it, an empty table and a failed read look the same, and the check
	// would call a machine it never looked at clean.
	HostRoutesRead bool

	// PublishedPorts is what running containers publish on the host side, and
	// WSLNetworkingMode is the `networkingMode` from ~/.wslconfig ("" means the
	// default, NAT). PublishScopeLAN is `network.publish-scope`. Together they
	// answer whether a published port is reachable beyond this machine (#507).
	PublishedPorts    []PublishedPort
	WSLNetworkingMode string
	PublishScopeLAN   bool
	// PortHolders is who holds each port on every interface on the Windows
	// side, read from the OS socket table (#540): Skrog's relay, something
	// else, or nobody. Read only under publish-scope lan with a port to relay;
	// PortHoldersRead says whether it was, and PortHoldersErr why not.
	PortHolders     map[int]winlisten.Holder
	PortHoldersRead bool
	PortHoldersErr  string

	// AutostartIntent is the recorded `autostart` setting (#515): "on", "off",
	// or "" when none was recorded. Compared with Session0.AutostartConfigured,
	// it tells "turned off on purpose" from "went missing".
	AutostartIntent string
	// AuditEventLog is the `audit.eventlog` setting (#585), and
	// EventSourceRegistered whether the "Skrog" Event Log source is registered.
	AuditEventLog         bool
	EventSourceRegistered bool
	// enableAutostart re-registers the logon entry for --fix; nil when the
	// caller supplied none. Unexported: a capability, not a fact to report.
	enableAutostart func() error

	// ContainerListeners is what is listening INSIDE each container that
	// publishes a TCP port, keyed by container ID and read from the container's
	// own network namespace (#510). A container absent from the map was not
	// measured -- engine down, or its namespace could not be read -- which is
	// not the same as "listening on nothing".
	ContainerListeners map[string][]procnet.Listener

	// MountTransport is what the engine distro actually mounts Windows drives
	// over: "virtiofs", "9p", or "" when the engine was down and nothing was
	// measured (#327). Read live rather than inferred from ~/.wslconfig,
	// which disagrees with reality in both directions that matter.
	MountTransport string

	// Session0 is advisory guidance about unattended (no-logon) operation; see
	// checkSession0.
	Session0 Session0Info

	// Proxy is the configured engine proxy URL; ImportHostCAs whether host CA
	// trust is on (#62).
	Proxy         string
	ImportHostCAs bool

	// WindowsProxy is what the Windows proxy settings resolve to for the
	// engine's registry, and WindowsProxyErr why they could not be read (#659).
	WindowsProxy    winproxy.Resolved
	WindowsProxyErr error

	// VPNs are the corporate VPN clients detected from the host's active network
	// adapters, each with its recommended connectivity settings (#63).
	VPNs []vpnfingerprint.Match

	// CLI is the bundled docker CLI's install/PATH state (#66).
	CLI CLIStatus

	// GPU is the NVIDIA GPU-passthrough state (#83).
	GPU GPUStatus

	// GUI is the WSLg passthrough state (#582).
	GUI GUIStatus

	// Cache is the registry cache's state (#576), or nil when it was not
	// asked: the engine is down, or the caller supplied no probe.
	Cache *regcache.Status

	// Remotes are the registered remote engines (#138), so checkContext can tell
	// "docker is on a remote we know" from "docker is aimed somewhere odd".
	Remotes []remote.Info

	// Runner is the unattended-host setup (#150): auto-logon, autostart,
	// supervisor, engine. Its account fields are compared, never rendered.
	Runner runner.Facts

	// WSLSizing is the WSL2 VM.s effective sizing from the global ~/.wslconfig,
	// plus what Skrog.s own settings would change (#148).
	WSLSizing WSLSizingInfo

	// InjectedModules are third-party DLLs loaded into Skrog.s own process
	// (#166) -- endpoint-security agents, almost always. Reported because they
	// are the known cause of a supervisor crash no dump can explain.
	InjectedModules []hooks.Module
}

// GPUStatus describes GPU passthrough (#83): whether it is turned on in config,
// and — only when the engine is already running, so doctor never boots it (#82)
// — whether the distro actually sees the GPU and the CDI spec is installed.
type GPUStatus struct {
	// EngineInstalled gates the check; GPU is meaningless without an engine.
	EngineInstalled bool `json:"engineInstalled"`
	// ConfigEnabled is the `gpu` setting (`skrog enable-gpu`).
	ConfigEnabled bool `json:"configEnabled"`
	// Vendor is which vendor spec is configured (#185); empty means nvidia.
	Vendor string `json:"vendor,omitempty"`
	// Probed is true when the running engine was queried for the two below;
	// false means the engine was down, so they are not authoritative.
	Probed bool `json:"probed"`
	// Visible is true when /dev/dxg and the vendor's probe library are present.
	Visible bool `json:"visible"`
	// SpecInstalled is true when the CDI specs are present in the distro.
	SpecInstalled bool `json:"specInstalled"`
	// D3D12 is true when the Windows driver projects libd3d12.so, which
	// skrog.dev/gpu needs to render on the GPU (#583). Probed only when GPU
	// access is on.
	D3D12 bool `json:"d3d12"`
}

// CLIStatus describes the bundled docker CLI (#66): whether it is installed,
// where, whether its directory is on the user PATH, and which docker the shell
// actually resolves — so checkCLI can tell "installed and active" from "installed
// but Docker Desktop still wins".
type CLIStatus struct {
	Installed    bool   `json:"installed"`
	BinDir       string `json:"binDir"`
	OnPath       bool   `json:"onPath"`
	ActiveDocker string `json:"activeDocker,omitempty"`
	// ActiveOrigin is what `skrog version` attributed ActiveDocker to, empty
	// when nothing recognised it; ShadowScope is which PATH its directory is
	// on. Together they let checkCLI say what is actually in the way and what
	// would actually move it, instead of guessing Docker Desktop (#282).
	ActiveOrigin string          `json:"activeOrigin,omitempty"`
	ShadowScope  dockercli.Scope `json:"-"`
}

// CredHelper is one docker credential helper referenced by the CLI config, and
// whether its executable can be found. A referenced-but-missing helper is what
// broke `skrog migrate` live (docker-credential-wincred absent from PATH).
type CredHelper struct {
	// Name is the helper's short name, e.g. "desktop", "wincred".
	Name string `json:"name"`
	// Source says where it was configured: "credsStore" or "credHelpers[<reg>]".
	Source string `json:"source"`
	// Binary is the executable docker will exec, e.g. "docker-credential-wincred".
	Binary string `json:"binary"`
	// Resolved is true when Binary was found on PATH; Path is where.
	Resolved bool   `json:"resolved"`
	Path     string `json:"path,omitempty"`
}

// DiskInfo is free/total space on a volume, in bytes. Err is set when the query
// failed (a non-Windows host, or a path that does not exist yet).
type DiskInfo struct {
	Path       string `json:"path"`
	FreeBytes  uint64 `json:"freeBytes"`
	TotalBytes uint64 `json:"totalBytes"`
	Err        string `json:"err,omitempty"`
}

// EngineDisk is one local engine's disk use and the volume it grows on.
type EngineDisk struct {
	Name string `json:"name"`
	// UsedBytes is what the engine's data holds today.
	UsedBytes uint64   `json:"usedBytes"`
	Disk      DiskInfo `json:"disk"`
}

// SSHAgentInfo is how `docker build --ssh default` would find an SSH agent.
// Err is set when the question could not be asked (a non-Windows host).
type SSHAgentInfo struct {
	// AuthSock is SSH_AUTH_SOCK when set; buildx prefers it over the pipe.
	AuthSock string `json:"authSock,omitempty"`
	// PipeExists is true when the Windows OpenSSH agent pipe is present.
	PipeExists bool   `json:"pipeExists"`
	Err        string `json:"err,omitempty"`
}

// MultiArchInfo is the foreign-architecture emulation available to the default
// buildx driver (#384). Probed is false when the engine was down, in which case
// Handlers says nothing — doctor never boots a distro to answer (#82).
//
// The handlers are read from the WSL2 utility VM's binfmt_misc table, which
// every distro on the machine shares, so an entry here may belong to someone's
// Ubuntu rather than to Skrog.
type MultiArchInfo struct {
	Probed   bool     `json:"probed"`
	Handlers []string `json:"handlers,omitempty"`
}

// Session0Info carries the advisory session-0 guidance. Verifying the account
// right reliably needs elevation, so doctor explains it rather than asserting a
// value it may not be able to read as a standard user.
type Session0Info struct {
	// AutostartConfigured is true when a logon autostart is registered; it is
	// the common path and makes the session-0 note purely informational.
	AutostartConfigured bool `json:"autostartConfigured"`
}

// GatherOptions locates what Gather needs.
type GatherOptions struct {
	StateDir   string
	SkrogBin   string
	AppVersion string
	// AutostartConfigured reports whether logon autostart is set up; supplied by
	// the caller because it lives in an OS-specific package.
	AutostartConfigured bool
	// AutostartIntent is the recorded `autostart` setting: "on", "off", or ""
	// on an install that never recorded one (#515). EnableAutostart re-registers
	// the Run entry, for --fix; nil disables the fix.
	AutostartIntent string
	EnableAutostart func() error
	// EventSourceRegistered reports whether the Event Log source is registered;
	// supplied by the caller because the registry read is Windows-only.
	EventSourceRegistered bool
	// PublishedPorts lists what running containers publish, supplied by the
	// caller for the same reason: it needs the engine transport, which lives in
	// cmd/skrog and which this package deliberately knows nothing about.
	// Nil is allowed and means "not asked".
	PublishedPorts func(ctx context.Context) []PublishedPort
	// RegistryCache reads the registry cache's state, reachability included
	// (#576). Supplied by the caller because it drives the docker CLI. Nil is
	// allowed and means "not asked"; so does a nil return.
	RegistryCache func(ctx context.Context) *regcache.Status
	// DockerNetworks lists the engine's network subnets (#540); same reason
	// as PublishedPorts. Nil is allowed and means "not asked".
	DockerNetworks func(ctx context.Context) []DockerNetwork
}

// Gather reads the machine into Facts, degrading gracefully: doctor is what you
// run when things are broken, so a component that cannot be read is recorded as
// unknown rather than aborting the run.
func Gather(ctx context.Context, opts GatherOptions) Facts {
	stateDir := opts.StateDir
	pOpts := provision.Options{StateDir: stateDir}
	p := &provision.Provisioner{}
	w := wsl.NewFast()
	defer w.Close()

	f := Facts{
		StateDir:   stateDir,
		AppVersion: opts.AppVersion,
		Desired:    string(supervise.ReadDesired(stateDir)),
		Session0:   Session0Info{AutostartConfigured: opts.AutostartConfigured},

		AutostartIntent:       opts.AutostartIntent,
		enableAutostart:       opts.EnableAutostart,
		EventSourceRegistered: opts.EventSourceRegistered,
	}

	f.WSLFastPath, f.WSLFastPathWhy = w.Accelerated()

	if st, err := w.Status(ctx); err != nil {
		f.WSLErr = err.Error()
	} else {
		f.WSL = st
	}

	f.Report = (&version.Collector{
		App:         opts.AppVersion,
		Env:         version.Env{SkrogBin: opts.SkrogBin},
		WSL:         w,
		Provisioner: p,
		Options:     pOpts,
	}).Collect(ctx)

	// Reachability is a host-side probe that never boots a stopped distro (#82).
	if f.Report.Engine.Installed {
		pOpts.Distro = f.Report.Engine.Distro
		f.EngineReachable = p.EngineRunning(ctx, pOpts)
		f.EngineIdle = supervise.ReadEngineState(stateDir) == supervise.EngineIdle
		f.GPU.EngineInstalled = true
		f.GUI.EngineInstalled = true
	}
	f.SupervisorHeld = supervise.Held(stateDir)
	f.StartFailure = supervise.ReadStartFailure(stateDir)

	// Only under the lock: the endpoint record outlives a supervisor killed
	// hard, and comparing against a pipe nothing is serving would be worse than
	// not comparing at all (#273).
	f.ServedEndpoint, f.ActiveEndpoint = endpointFacts(ctx, stateDir,
		f.SupervisorHeld, f.Report.Context,
		supervise.ReadEndpoint,
		(&dockerctx.Manager{}).EndpointOf)

	f.CredHelpers = discoverCredHelpers(dockerConfigPath(), execLookPath)
	f.Disk = diskInfo(engineDataDir(stateDir))
	f.OtherEngines = otherEngineDisks(stateDir)
	f.SSHAgent = sshAgentInfo()

	if c, err := config.Load(stateDir); err == nil {
		f.Proxy = c.Proxy
		f.ImportHostCAs = c.ImportHostCAs
		f.GPU.ConfigEnabled = c.GPU
		f.GPU.Vendor = c.GPUVendor
		pOpts.GPUVendor = c.GPUVendor
		f.GUI.ConfigEnabled = c.GUI
		f.DiskWarnBelow = c.DiskWarnBelow
		f.EmulationPlatforms = c.EmulationPlatforms
		f.PublishScopeLAN = c.PublishScope == config.PublishScopeLAN
		f.AuditEventLog = c.AuditEventLog
	}

	// GPU distro probes only when the engine is already up: GPUAvailable uses
	// wsl exec, which would boot a stopped distro, and doctor must not (#82).
	if f.EngineReachable {
		f.GPU.Probed = true
		f.GPU.Visible = p.GPUAvailable(ctx, pOpts)
		f.GPU.SpecInstalled = p.GPUSpecInstalled(ctx, pOpts)
		if f.GPU.ConfigEnabled {
			f.GPU.D3D12 = p.D3D12Available(ctx, pOpts)
		}
		// Same gate (#82): the socket probe execs in the distro. Only when GUI
		// is on, so an install that never asked for it pays no round trip.
		if f.GUI.ConfigEnabled {
			f.GUI.Probed = true
			f.GUI.Sockets, f.GUI.ProbeErr = p.GUISockets(ctx, pOpts)
			f.GUI.SpecInstalled = p.GUISpecInstalled(ctx, pOpts)
		}
		// Same gate, same reason (#82): reading the handler table execs in the
		// distro, and doctor must never boot a stopped one to answer.
		f.MultiArch.Probed = true
		f.MultiArch.Handlers = p.BinfmtHandlers(ctx, pOpts)
		// Same gate again (#82). One grep of /proc/mounts, and the only
		// honest way to answer "am I on virtiofs": the config file says what
		// was asked for, not what took.
		f.MountTransport = p.MountTransport(ctx, pOpts)
		// Same gate (#82): it reads the engine's own records.
		if uses, err := (&integrate.Manager{WSL: w, StateDir: stateDir}).Uses(ctx, pOpts.Distro); err == nil {
			f.DistroFiles, f.DistroFilesRead = uses, true
			if slices.ContainsFunc(uses, func(u integrate.Use) bool { return !u.Mounted }) {
				ds, _ := w.List(ctx)
				for _, d := range ds {
					f.WSLDistros = append(f.WSLDistros, d.Name)
				}
			}
		}
		// Published ports come from the caller (see GatherOptions): listing them
		// needs the engine transport, which lives in cmd/skrog.
		if opts.DockerNetworks != nil {
			f.DockerNetworks = opts.DockerNetworks(ctx)
			// Read only when there is something to compare them with: it is
			// a PowerShell start, about a second.
			if len(f.DockerNetworks) > 0 {
				f.HostRoutes, f.HostRoutesRead = gatherRoutes(ctx)
			}
		}
		if opts.PublishedPorts != nil {
			f.PublishedPorts = opts.PublishedPorts(ctx)
		}
		// One OS call, and only when the answer is used: the relay exists only
		// under publish-scope lan, and only for TCP beyond loopback (#540).
		if f.PublishScopeLAN && len(relayable(f.PublishedPorts)) > 0 {
			if ls, err := listWindowsListeners(); err != nil {
				f.PortHoldersErr = err.Error()
			} else {
				f.PortHolders, f.PortHoldersRead = winlisten.Holders(ls), true
			}
		}
		// Same gate (#82): the reachability half execs in the distro (#576).
		if opts.RegistryCache != nil {
			f.Cache = opts.RegistryCache(ctx)
		}
		// Same gate (#82), and only for containers that publish TCP: one
		// exec reads every such container's listening sockets (#510).
		if ids := tcpPublishers(f.PublishedPorts); len(ids) > 0 {
			f.ContainerListeners = p.ContainerListeners(ctx, pOpts, ids)
		}
	}

	// Read rather than assumed: ~/.wslconfig says what was ASKED for, and for
	// this question that is the right source -- mirrored is opt-in, so its
	// absence is the default, NAT.
	if p, err := wslconfig.Path(); err == nil {
		if wc, err := wslconfig.Load(p); err == nil {
			if v, ok := wc.Get("networkingMode"); ok {
				f.WSLNetworkingMode = strings.ToLower(strings.TrimSpace(v))
			}
		}
	}

	// The proxy Windows uses now, for the system-proxy check (#659). Bounded:
	// a PAC download or WPAD lookup that hangs must not hold doctor.
	pctx, pcancel := context.WithTimeout(ctx, 10*time.Second)
	f.WindowsProxy, f.WindowsProxyErr = winproxy.Resolve(pctx, winproxy.DefaultTarget)
	pcancel()

	f.VPNs = vpnfingerprint.Detect(gatherAdapters(ctx))
	f.CLI = gatherCLIStatus(stateDir)
	// Best-effort: an unreadable remotes dir means "no remotes", not a failure.
	f.Remotes, _ = (&remote.Manager{StateDir: stateDir}).List()

	// Runner readiness (#150). The Winlogon read is a plain HKLM query (no
	// elevation) and the rest reuses facts already gathered above.
	f.Runner = runner.Facts{
		AutostartRegistered: opts.AutostartConfigured,
		SupervisorRunning:   f.SupervisorHeld,
		Engine:              runnerEngineState(f),
	}
	if w, err := runner.ReadWinlogon(); err == nil {
		f.Runner.AutoLogonConfigured = w.Configured()
		f.Runner.AutoLogonUser, f.Runner.AutoLogonDomain = w.DefaultUserName, w.DefaultDomainName
		f.Runner.PlaintextPassword = w.HasDefaultPassword
	}
	f.Runner.CurrentUser, f.Runner.CurrentDomain = runner.CurrentAccount()
	// Probed here too, so `skrog doctor` on a runner covers sleep as well —
	// otherwise Evaluate would see no power facts and stay silent about it.
	f.Runner.Power = runner.ReadPower()

	// Third-party DLLs in this very process (#166): read from our own module
	// list, so it costs a snapshot call and no privileges.
	f.InjectedModules = hooks.Injected()

	// The global ~/.wslconfig, read only (#148).
	f.WSLSizing = gatherWSLSizing(stateDir)

	return f
}

// gatherCLIStatus reads the bundled docker CLI's install and PATH state (#66).
func gatherCLIStatus(stateDir string) CLIStatus {
	s := CLIStatus{}
	if stateDir == "" {
		return s
	}
	s.BinDir = filepath.Join(stateDir, "bin")
	if _, err := os.Stat(filepath.Join(s.BinDir, "docker.exe")); err == nil {
		s.Installed = true
	}
	if onPath, err := dockercli.UserPathContains(s.BinDir); err == nil {
		s.OnPath = onPath
	}
	if active, err := execLookPath("docker"); err == nil {
		s.ActiveDocker = active
		activeDir := filepath.Dir(active)
		// Only interesting when something else wins: the scope of our own bin
		// dir is never in question, and PathScopeOf reads the registry.
		if !strings.EqualFold(filepath.Clean(activeDir), filepath.Clean(s.BinDir)) {
			s.ShadowScope = dockercli.PathScopeOf(activeDir)
			for _, b := range version.FindDockerBinaries(version.Env{SkrogBin: s.BinDir}) {
				if strings.EqualFold(b.Path, active) {
					s.ActiveOrigin = string(b.Origin)
					break
				}
			}
		}
	}
	return s
}

// gatherAdapters reads the host's network adapters via Get-NetAdapter (a
// standard-user cmdlet, no elevation). It degrades to nil off Windows or when
// the cmdlet is unavailable: VPN detection is advisory, so a missing reading is
// simply "no VPN detected", never an error.
func gatherAdapters(ctx context.Context) []vpnfingerprint.Adapter {
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
		"Get-NetAdapter | Select-Object Name,InterfaceDescription,Status | ConvertTo-Json -Compress")
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	return parseAdapters(out)
}

// parseAdapters turns Get-NetAdapter's JSON into adapters. ConvertTo-Json emits
// a bare object for a single adapter and an array for several, so both shapes
// are handled. Pure, so the parsing is unit-tested without a host.
func parseAdapters(jsonOut []byte) []vpnfingerprint.Adapter {
	type raw struct {
		Name                 string `json:"Name"`
		InterfaceDescription string `json:"InterfaceDescription"`
		Status               string `json:"Status"`
	}
	trimmed := bytes.TrimSpace(jsonOut)
	if len(trimmed) == 0 {
		return nil
	}
	var many []raw
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &many); err != nil {
			return nil
		}
	} else {
		var one raw
		if err := json.Unmarshal(trimmed, &one); err != nil {
			return nil
		}
		many = []raw{one}
	}
	out := make([]vpnfingerprint.Adapter, 0, len(many))
	for _, r := range many {
		out = append(out, vpnfingerprint.Adapter{
			Name:        r.Name,
			Description: r.InterfaceDescription,
			// Get-NetAdapter reports "Up" for a connected adapter.
			Up: r.Status == "Up",
		})
	}
	return out
}

// dockerConfigPath returns the docker CLI config location, honoring DOCKER_CONFIG.
func dockerConfigPath() string {
	if d := os.Getenv("DOCKER_CONFIG"); d != "" {
		return filepath.Join(d, "config.json")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".docker", "config.json")
}

// engineDataDir is the volume whose free space matters: the distro's VHDX grows
// there. It mirrors provision's default (StateDir\distro) without importing its
// unexported helper.
func engineDataDir(stateDir string) string {
	if stateDir == "" {
		return ""
	}
	return filepath.Join(stateDir, "distro")
}

func execLookPath(name string) (string, error) { return exec.LookPath(name) }

// discoverCredHelpers reads the docker CLI config and reports each referenced
// credential helper with whether its binary resolves. Pure but for the injected
// lookPath and the file read, so the parsing is unit-tested via parseCredHelpers.
func discoverCredHelpers(configPath string, lookPath func(string) (string, error)) []CredHelper {
	if configPath == "" {
		return nil
	}
	b, err := os.ReadFile(configPath)
	if err != nil {
		return nil // no config, or unreadable: nothing configured to check
	}
	return parseCredHelpers(b, lookPath)
}

// parseCredHelpers turns a docker config.json into the list of helpers it wires
// up, deduplicated, each resolved against lookPath.
func parseCredHelpers(configJSON []byte, lookPath func(string) (string, error)) []CredHelper {
	var cfg struct {
		CredsStore  string            `json:"credsStore"`
		CredHelpers map[string]string `json:"credHelpers"`
	}
	if err := json.Unmarshal(configJSON, &cfg); err != nil {
		return nil
	}

	seen := map[string]bool{}
	var out []CredHelper
	add := func(name, source string) {
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		bin := "docker-credential-" + name
		h := CredHelper{Name: name, Source: source, Binary: bin}
		if path, err := lookPath(bin); err == nil {
			h.Resolved, h.Path = true, path
		}
		out = append(out, h)
	}

	add(cfg.CredsStore, "credsStore")
	for registry, name := range cfg.CredHelpers {
		add(name, "credHelpers["+registry+"]")
	}
	return out
}

// WSLSizingInfo is the WSL2 VM's sizing picture (#148): what ~/.wslconfig sets
// today, what Skrog's settings ask for that is not there yet, and the host's
// RAM — which is what WSL's 50% default is half of, and therefore the only way
// to tell a sensible default from a tight one.
type WSLSizingInfo struct {
	Path      string            `json:"path"`
	Effective map[string]string `json:"effective"`
	// Pending renders each unapplied change as "key=value".
	Pending []string `json:"pending,omitempty"`
	// HostBytes is physical RAM; 0 when it could not be read, which the check
	// treats as "do not judge".
	HostBytes uint64 `json:"hostBytes,omitempty"`
	// MemoryPageSize is `[experimental] memoryPageSize` (WSL 3.1+, #613) and
	// InstanceIdleTimeout `[general] instanceIdleTimeout`, which the WSL
	// settings app's "Keep WSL VM alive" sets to -1. Reported, never written:
	// neither is Skrog's to manage.
	MemoryPageSize      string `json:"memoryPageSize,omitempty"`
	InstanceIdleTimeout string `json:"instanceIdleTimeout,omitempty"`
	Err                 string `json:"err,omitempty"`
}

// gatherWSLSizing reads the global ~/.wslconfig and compares it with Skrog's
// recorded wsl.* settings. Read-only: doctor never writes a file every distro
// on the machine shares.
func gatherWSLSizing(stateDir string) WSLSizingInfo {
	info := WSLSizingInfo{Effective: map[string]string{}, HostBytes: hostRAM()}
	path, err := wslconfig.Path()
	if err != nil {
		info.Err = err.Error()
		return info
	}
	info.Path = path
	f, err := wslconfig.Load(path)
	if err != nil {
		info.Err = err.Error()
		return info
	}
	info.Effective = f.All()
	info.MemoryPageSize, _ = f.GetIn("experimental", "memoryPageSize")
	info.InstanceIdleTimeout, _ = f.GetIn("general", "instanceIdleTimeout")

	desired, _ := config.WSLDesired(stateDir)
	for _, c := range f.Plan(desired) {
		info.Pending = append(info.Pending, c.Key+"="+c.New)
	}
	return info
}

// endpointFacts gathers the pair checkContext compares: what the running
// supervisor bound, and what the active docker context points at.
//
// Split out with its dependencies as parameters because inline in Gather it had
// no coverage at all -- deleting the context lookup reverted #283 entirely and
// the whole suite stayed green (#289). Gather itself cannot be unit-tested: it
// reads WSL, the registry, the filesystem and an engine.
//
// Both lookups are best-effort and both halves must be present to mean
// anything. No supervisor means nothing was bound; no record means nothing to
// compare; a context that cannot be inspected must never be assumed to match,
// because "equal" is what suppresses the warning.
func endpointFacts(
	ctx context.Context,
	stateDir string,
	supervisorHeld bool,
	activeContext string,
	readEndpoint func(string) (supervise.Endpoint, bool),
	endpointOf func(context.Context, string) (string, error),
) (served, active string) {
	// Only under the lock: the record outlives a supervisor killed hard, and
	// naming a pipe nothing is listening on is worse than saying nothing (#273).
	if !supervisorHeld {
		return "", ""
	}
	e, ok := readEndpoint(stateDir)
	if !ok {
		return "", ""
	}
	served = pipeproxy.DockerHostFor(e.Pipe)
	if activeContext != "" {
		active, _ = endpointOf(ctx, activeContext)
	}
	return served, active
}

// PublishedPort is one host-side port mapping of a running container.
//
// HostIP is what dockerd reports for the mapping INSIDE the distro, which is
// why it is not the answer to "can anything reach this": it is 0.0.0.0 in the
// ordinary case, and the address that matters is the one WSL binds on the
// Windows side.
type PublishedPort struct {
	Container string `json:"container"`
	HostIP    string `json:"hostIp"`
	HostPort  int    `json:"hostPort"`
	Proto     string `json:"proto"`
	// ContainerID and ContainerPort are the other end of the mapping: the
	// container, and the port inside it that -p forwards to (#510). The
	// right-hand side of `-p 8080:80` is 80.
	ContainerID   string `json:"containerId,omitempty"`
	ContainerPort int    `json:"containerPort,omitempty"`
}

// listWindowsListeners reads the Windows socket table; tests replace it.
var listWindowsListeners = winlisten.List

// relayable is the published ports the publish-scope relay carries: TCP, not
// bound to loopback (docs/ports.md).
func relayable(ports []PublishedPort) []PublishedPort {
	var out []PublishedPort
	for _, p := range ports {
		if strings.EqualFold(p.Proto, "tcp") && !LoopbackOnly(p) {
			out = append(out, p)
		}
	}
	return out
}

// tcpPublishers is the distinct IDs of containers publishing a TCP port, in
// first-seen order.
func tcpPublishers(ports []PublishedPort) []string {
	var ids []string
	seen := map[string]bool{}
	for _, p := range ports {
		if !strings.EqualFold(p.Proto, "tcp") || p.ContainerID == "" || seen[p.ContainerID] {
			continue
		}
		seen[p.ContainerID] = true
		ids = append(ids, p.ContainerID)
	}
	return ids
}

// LoopbackOnly reports whether a port was published on a loopback address
// (`-p 127.0.0.1:5432:5432`): kept on this machine on purpose, so it is
// neither relayed to the LAN nor a finding when it is not reachable there.
func LoopbackOnly(p PublishedPort) bool {
	ip := net.ParseIP(p.HostIP)
	return ip != nil && ip.IsLoopback()
}

// gatherRoutes reads Windows' IPv4 routes via Get-NetRoute, a standard-user
// cmdlet, and reports whether it could. Get-NetRoute goes through WMI, which
// can hang, so the read is bounded: doctor must finish even when WMI does not.
func gatherRoutes(ctx context.Context) ([]HostRoute, bool) {
	ctx, cancel := context.WithTimeout(ctx, routeReadTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
		"Get-NetRoute -AddressFamily IPv4 | Select-Object DestinationPrefix,InterfaceAlias | ConvertTo-Json -Compress")
	out, err := cmd.Output()
	if err != nil {
		return nil, false
	}
	routes := parseRoutes(out)
	// Every Windows machine has routes (loopback at least), so nothing parsed
	// means the output was not what was asked for.
	return routes, len(routes) > 0
}

// routeReadTimeout bounds gatherRoutes. A PowerShell start is about a second.
const routeReadTimeout = 15 * time.Second

// parseRoutes turns Get-NetRoute's JSON into routes; a single route comes as
// a bare object, several as an array.
func parseRoutes(jsonOut []byte) []HostRoute {
	type raw struct {
		DestinationPrefix string `json:"DestinationPrefix"`
		InterfaceAlias    string `json:"InterfaceAlias"`
	}
	trimmed := bytes.TrimSpace(jsonOut)
	if len(trimmed) == 0 {
		return nil
	}
	var many []raw
	if trimmed[0] == '[' {
		if json.Unmarshal(trimmed, &many) != nil {
			return nil
		}
	} else {
		var one raw
		if json.Unmarshal(trimmed, &one) != nil {
			return nil
		}
		many = []raw{one}
	}
	out := make([]HostRoute, 0, len(many))
	for _, r := range many {
		out = append(out, HostRoute{Prefix: r.DestinationPrefix, Interface: r.InterfaceAlias})
	}
	return out
}
