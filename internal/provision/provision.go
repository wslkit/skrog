package provision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/wslkit/skrog/internal/engineconfig"
	"github.com/wslkit/skrog/internal/gpu"
	"github.com/wslkit/skrog/internal/gui"
	"github.com/wslkit/skrog/internal/integrate"
	"github.com/wslkit/skrog/internal/regcache"
	"github.com/wslkit/skrog/internal/release"
	"github.com/wslkit/skrog/internal/rootfsverify"
	"github.com/wslkit/skrog/internal/winpath"
	"github.com/wslkit/skrog/internal/wsl"
)

// DefaultDistro is the WSL distribution Skrog imports. Deliberately distinct
// so it never collides with a user's own Ubuntu (PLAN §04).
const DefaultDistro = "skrog-engine"

// BackendDistro is the engine backend: a WSL2 distro Skrog imports, owns and
// can pin. It is the only one.
//
// There was briefly a second (#335), a WSL container session where Microsoft
// shipped the engine. It was removed in #451 -- it served a different engine
// with a different API surface, which is the one thing Skrog exists not to
// do. See backendLegacySession for the only trace that remains.
const BackendDistro = "distro"

// backendLegacySession is the value the removed backend wrote into the
// manifest (#451). Nothing produces it any more; it is matched so that an
// install created by Skrog 0.6.x is recognised and told what to do, rather
// than reported as "no install found" -- which is both wrong and unactionable
// when there plainly is one.
//
// Unexported on purpose: it is a migration detail, not a backend.
const backendLegacySession = "wslc"

// distroNameRE bounds what a distro name may contain (#93). Names flow into
// shells (the /mnt/wsl share/unshare scripts pass them as positional args, but
// the unshare's rm -rf operates on a path derived from the name) and into a
// profile-script line by wsl-integrate. Restricting to this charset — and
// forbidding the path-traversal spellings — closes the whole class rather than
// auditing each call site; every legitimate name (the default, a user's
// --distro) already fits.
var distroNameRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func validateDistroName(name string) error {
	if !distroNameRE.MatchString(name) || name == "." || name == ".." {
		return fmt.Errorf("invalid distro name %q: use letters, digits, dot, dash, underscore", name)
	}
	return nil
}

// EngineSocket is where dockerd listens inside the distro.
const EngineSocket = "/var/run/docker.sock"

// Options configures an install. Zero values get sensible defaults, so callers
// only set what they mean to change.
type Options struct {
	// Distro is the WSL distribution name. Defaults to DefaultDistro.
	Distro string
	// StateDir holds the manifest and the rootfs cache.
	// Defaults to %LOCALAPPDATA%\Skrog.
	StateDir string
	// CacheDir is where the verified rootfs download is kept, shared by every
	// engine of one machine (#539): a second engine imports the tarball the
	// first one already fetched and checked, instead of downloading 200 MB
	// again. Empty means StateDir, which is the layout every existing install
	// has. The checksum is verified on every use, so a shared cache is only
	// ever a place bytes are kept, never a thing trusted.
	CacheDir string
	// DataDir is where the distro's VHDX lives. Defaults to StateDir\distro.
	// Exposed because "move it off C:" is a perennial request (PLAN §03).
	DataDir string
	// RootfsURL and RootfsSHA256 identify the rootfs to install. The checksum
	// is mandatory: an unverified rootfs becomes root inside the engine VM.
	RootfsURL    string
	RootfsSHA256 string
	// EngineVersion is recorded in the manifest for `skrog version`.
	EngineVersion string
	// Headless suppresses anything that would wait for a human.
	Headless bool
	// StartTimeout bounds the wait for dockerd's socket. Defaults to 60s.
	StartTimeout time.Duration
	// Network configures the engine for corporate networks (#62): a proxy for
	// dockerd's pulls and extra CA certificates to trust. Applied on every
	// engine start, so a rootfs re-import keeps it.
	Network NetConfig
	// GPUEnabled writes the NVIDIA CDI spec into the distro so containers can use
	// the GPU (#83). Like Network, applied on every engine start so a rootfs
	// re-import keeps it.
	GPUEnabled bool
	// EmulationPlatforms are the foreign architectures to register QEMU
	// interpreters for (#462), comma-separated GOARCH values. Empty -- the
	// default -- registers nothing and costs nothing.
	//
	// Applied on every engine start, like GPU and Network, because
	// binfmt_misc lives in the kernel and `wsl --shutdown` wipes it.
	EmulationPlatforms string
	// GPUVendor picks which vendor's CDI spec applyCDISpecs writes (#185).
	// Empty means gpu.DefaultVendor, so an install that predates this stays
	// NVIDIA.
	GPUVendor string
	// GUIEnabled writes the WSLg CDI spec into the distro so containers can
	// open windows and play sound (#582). Applied on every engine start, like
	// GPUEnabled.
	GUIEnabled bool
	// VerifySignature checks the rootfs Sigstore signature before importing, in
	// addition to the always-enforced checksum (#147). Opt-in, because it needs
	// cosign on PATH and an air-gapped install has no transparency log to reach.
	VerifySignature bool
}

// NetConfig is the corporate-network configuration applied to the engine.
type NetConfig struct {
	// Proxy is the HTTP(S) proxy URL for dockerd (empty = none). NoProxy is the
	// comma-separated bypass list.
	Proxy   string
	NoProxy string
	// ProxyNote says where Proxy came from when it was not typed in, as with
	// `network.proxy system` (#659). Logged at start, so the supervisor log
	// says what the engine was given and why.
	ProxyNote string
	// HostCAPEM is a PEM bundle of extra root CAs to trust — the fix for a
	// TLS-inspecting corporate proxy whose root the engine does not know. Empty
	// removes any Skrog-installed host CAs.
	HostCAPEM []byte
}

func (o Options) withDefaults() Options {
	if o.Distro == "" {
		o.Distro = DefaultDistro
	}
	if o.StateDir == "" {
		o.StateDir = defaultStateDir()
	}
	if o.DataDir == "" {
		o.DataDir = filepath.Join(o.StateDir, "distro")
	}
	if o.StartTimeout == 0 {
		o.StartTimeout = 60 * time.Second
	}
	return o
}

func defaultStateDir() string {
	if base := os.Getenv("LOCALAPPDATA"); base != "" {
		return filepath.Join(base, "Skrog")
	}
	// Non-Windows only happens in tests; keep it deterministic rather than
	// panicking so the package stays testable everywhere.
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "skrog")
	}
	return filepath.Join(home, ".skrog")
}

// Manifest records what an install put on the machine, so uninstall can remove
// exactly that and `skrog version` can report it without re-deriving anything.
type Manifest struct {
	// Backend is which engine this install uses (#335). Empty or
	// BackendDistro means Skrog's own WSL2 distro, which is now the only
	// thing it can mean for an install this version created.
	//
	// It is still read, because an install written by 0.6.x may hold the
	// removed session backend's value; see Manifest.IsLegacySession.
	//
	// Empty rather than "distro" on existing installs, and omitempty on the
	// way out, so the manifest of a distro install is byte-identical to what
	// it was. Read it through Manifest.BackendName.
	Backend       string    `json:"backend,omitempty"`
	Distro        string    `json:"distro"`
	DataDir       string    `json:"dataDir"`
	RootfsURL     string    `json:"rootfsUrl"`
	RootfsSHA256  string    `json:"rootfsSha256"`
	EngineVersion string    `json:"engineVersion"`
	InstalledAt   time.Time `json:"installedAt"`
	// WSLVersion is what WSL reported at install time, useful when diagnosing
	// a machine whose WSL was updated afterwards.
	WSLVersion string `json:"wslVersion,omitempty"`
	// EngineRef is the revisioned engine label ("29.7.2-4"), which is the unit
	// an upgrade moves between -- EngineVersion is only the dockerd version, and
	// two rootfs revisions can carry the same one (#65). Empty on installs that
	// predate this field.
	EngineRef string `json:"engineRef,omitempty"`
	// PreviousEngineRef is where `skrog engine rollback` goes back to: the ref
	// that was installed before the last upgrade.
	PreviousEngineRef string `json:"previousEngineRef,omitempty"`
	// UpgradedAt is when the last engine upgrade landed.
	UpgradedAt time.Time `json:"upgradedAt,omitempty"`
	// DockerContextHost is the endpoint this install wired the shared `skrog`
	// docker context to (#217).
	//
	// The context is a single global object, so two installs on one machine
	// contend for it. Recording what we pointed it at is how `skrog
	// uninstall` can tell "this context is mine to remove" from "another
	// install owns it now" -- without which removing the second install broke
	// the first. Empty on installs that predate this field, and on machines
	// with no docker CLI to wire.
	DockerContextHost string `json:"dockerContextHost,omitempty"`
	// DockerContextPrevious is where the context pointed BEFORE this install
	// took it over. Uninstall hands it back rather than deleting a context
	// another install is still using. Empty means this install created the
	// context, and removing it is then the correct cleanup.
	DockerContextPrevious string `json:"dockerContextPrevious,omitempty"`
}

// Provisioner performs installs and removals.
type Provisioner struct {
	// WSL drives wsl.exe. Defaults to the real implementation.
	WSL wsl.WSL
	// Fetcher retrieves the rootfs. Defaults to HTTP.
	Fetcher Fetcher
	// Logger receives progress. Defaults to slog.Default().
	Logger *slog.Logger
	// DistroBasePath reports the folder WSL keeps a distro's disk in. Defaults
	// to wsl.DistroBasePath; tests replace it. Uninstall uses it to prove a
	// distro it found by default name is its own (#610).
	DistroBasePath func(distro string) (string, error)

	// defaultWSL is the backend built on first use and reused thereafter.
	//
	// Memoised rather than constructed per call, which is what this used to do.
	// The default backend now holds a COM apartment on a thread of its own
	// (#356), and building one per call would start a thread per call — the
	// supervisor asks on every health tick.
	wslOnce    sync.Once
	defaultWSL wsl.WSL
}

func (p *Provisioner) wsl() wsl.WSL {
	if p.WSL != nil {
		return p.WSL
	}
	p.wslOnce.Do(func() { p.defaultWSL = wsl.NewFast() })
	return p.defaultWSL
}

func (p *Provisioner) fetcher() Fetcher {
	if p.Fetcher != nil {
		return p.Fetcher
	}
	return HTTPFetcher{}
}

func (p *Provisioner) logger() *slog.Logger {
	if p.Logger != nil {
		return p.Logger
	}
	return slog.Default()
}

// PreflightError reports that installation cannot proceed, carrying every
// problem so the user sees the full picture rather than one issue per run.
type PreflightError struct{ Report Report }

func (e *PreflightError) Error() string {
	msg := "preflight failed:"
	for _, p := range e.Report.Problems {
		msg += "\n- " + p.String()
	}
	return msg
}

// Install provisions the engine distro: preflight, verified download, import,
// then start.
//
// It is deliberately not idempotent over an existing distro — preflight refuses
// when the target is already registered, because that distro holds the user's
// images and volumes and silently reimporting would destroy them.
func (p *Provisioner) Install(ctx context.Context, opts Options) (*Manifest, error) {
	opts = opts.withDefaults()
	if err := validateDistroName(opts.Distro); err != nil {
		return nil, err
	}
	// Recorded absolute: the manifest is read later from another working
	// directory, and uninstall must find the same folder, not a namesake.
	if abs, err := filepath.Abs(opts.DataDir); err == nil {
		opts.DataDir = abs
	}
	if opts.RootfsURL == "" {
		return nil, fmt.Errorf("install: RootfsURL is required")
	}

	report, err := p.Preflight(ctx, opts)
	if err != nil {
		return nil, err
	}
	for _, w := range report.Warnings {
		p.logger().Warn(w.Summary, "fix", w.Remedy)
	}
	if !report.OK {
		return nil, &PreflightError{Report: report}
	}

	rootfs := filepath.Join(opts.rootfsCacheDir(), filepath.Base(opts.RootfsURL))
	if err := p.fetchRootfs(ctx, opts.RootfsURL, opts.RootfsSHA256, rootfs); err != nil {
		return nil, err
	}

	// The checksum above is always enforced; a signature additionally ties the
	// bytes to the project's release workflow, which a forked manifest cannot
	// forge (#147). Opt-in, and a failure refuses the install rather than
	// importing something unverified.
	if opts.VerifySignature {
		if err := p.verifyRootfsSignature(ctx, opts, rootfs); err != nil {
			return nil, err
		}
	}

	if err := os.MkdirAll(opts.DataDir, 0o755); err != nil {
		return nil, fmt.Errorf("creating data dir %s: %w", opts.DataDir, err)
	}

	p.logger().Info("importing distro", "distro", opts.Distro, "dataDir", opts.DataDir)
	if err := p.wsl().Import(ctx, opts.Distro, opts.DataDir, rootfs); err != nil {
		return nil, fmt.Errorf("importing %s: %w", opts.Distro, err)
	}

	engineVersion := opts.EngineVersion
	if engineVersion == "" {
		// The rootfs records what it actually contains, which is more
		// trustworthy than a flag and is the only source available when the
		// rootfs came from --rootfs-url rather than the release manifest.
		engineVersion = p.engineVersionFromDistro(ctx, opts)
	}

	m := &Manifest{
		Distro:        opts.Distro,
		DataDir:       opts.DataDir,
		RootfsURL:     opts.RootfsURL,
		RootfsSHA256:  opts.RootfsSHA256,
		EngineVersion: engineVersion,
		InstalledAt:   time.Now().UTC(),
		WSLVersion:    report.Status.Version,
	}
	// Written before the engine starts: if start fails, uninstall still knows
	// what to clean up rather than leaving an orphaned distro behind.
	if err := p.writeManifest(opts, m); err != nil {
		return nil, err
	}

	if err := p.StartEngine(ctx, opts); err != nil {
		return m, fmt.Errorf("starting engine: %w", err)
	}
	return m, nil
}

// socketBusyScript counts ESTABLISHED connections to the engine socket inside
// the distro (ss ships in the rootfs via iproute2). The listening socket is
// state LISTEN and excluded.
const socketBusyScript = "ss -H -x state established src " + EngineSocket + " 2>/dev/null | wc -l"

// SocketBusy reports whether anything holds an active connection to the engine
// socket right now (#72). Called only when the pipe has no clients, so a
// positive result means a user the pipe cannot see — a docker client in an
// integrated distro over the /mnt/wsl share — is mid-operation, and idling the
// engine would kill its work. An error is returned so the caller can veto
// rather than stop on an unknown.
func (p *Provisioner) SocketBusy(ctx context.Context, opts Options) (bool, error) {
	opts = opts.withDefaults()
	out, err := p.wsl().Exec(ctx, opts.Distro, "root", "sh", "-c", socketBusyScript)
	if err != nil {
		return false, err
	}
	n := 0
	if _, e := fmt.Sscanf(strings.TrimSpace(out), "%d", &n); e != nil {
		return false, fmt.Errorf("parsing socket connection count %q: %w", out, e)
	}
	return n > 0, nil
}

// EngineVersionFile is where the rootfs records the engine it carries.
const EngineVersionFile = "/etc/skrog/engine-version"

// engineVersionFromDistro reads the version the rootfs declares. Best-effort:
// a rootfs without the marker is unusual but not a reason to fail an install,
// and `skrog version` reports an unknown engine rather than a wrong one.
func (p *Provisioner) engineVersionFromDistro(ctx context.Context, opts Options) string {
	out, err := p.wsl().Exec(ctx, opts.Distro, "root", "cat", EngineVersionFile)
	if err != nil {
		p.logger().Debug("rootfs declares no engine version",
			"file", EngineVersionFile, "error", err)
		return ""
	}
	return strings.TrimSpace(out)
}

// Host-CA install paths. The bundle is staged whole, then split into one file
// per certificate because Alpine's update-ca-certificates skips any .crt that is
// not exactly one certificate. The glob is Skrog's own, so turning the feature
// off removes exactly what it added.
const (
	hostCABundle = "/etc/skrog/host-cas-bundle.pem"
	hostCADir    = "/usr/local/share/ca-certificates"
	hostCAGlob   = hostCADir + "/skrog-host-*.crt"
)

// proxyEnv builds the shell env file dockerd sources: HTTP(S)_PROXY and NO_PROXY
// in both cases. Empty proxy yields an empty file (clears any prior setting).
func proxyEnv(proxy, noProxy string) string {
	proxy = strings.TrimSpace(proxy)
	if proxy == "" {
		return ""
	}
	var b strings.Builder
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		fmt.Fprintf(&b, "export %s=%q\n", k, proxy)
	}
	np := "localhost,127.0.0.1"
	if extra := strings.TrimSpace(noProxy); extra != "" {
		np += "," + extra
	}
	fmt.Fprintf(&b, "export NO_PROXY=%q\nexport no_proxy=%q\n", np, np)
	return b.String()
}

// applyNetwork writes the proxy env file and installs (or removes) the host CA
// bundle. Best-effort: a network-config failure logs but does not stop the
// engine, which must still come up. The one error it returns is a WSL failure that
// means nothing can run in the distro (#609): this is the start's first exec,
// so it is where a VM WSL cannot create shows up.
func (p *Provisioner) applyNetwork(ctx context.Context, opts Options) error {
	if opts.Network.ProxyNote != "" {
		p.logger().Info("engine proxy from the Windows settings", "proxy", opts.Network.Proxy,
			"noProxy", opts.Network.NoProxy, "note", opts.Network.ProxyNote)
	}
	envErr := p.writeDistroFile(ctx, opts, "/etc/skrog/network.env",
		[]byte(proxyEnv(opts.Network.Proxy, opts.Network.NoProxy)))
	if envErr != nil {
		p.logger().Warn("could not write engine proxy config", "error", envErr)
		if wsl.CannotRun(wsl.ErrorCode(envErr)) {
			return envErr // nothing else can run either; StartEngine stops here
		}
	}

	if len(opts.Network.HostCAPEM) > 0 {
		if err := p.writeDistroFile(ctx, opts, hostCABundle, opts.Network.HostCAPEM); err != nil {
			p.logger().Warn("could not stage host CAs", "error", err)
			return nil
		}
		// Split the bundle into one cert per file (Alpine requirement) under
		// Skrog's own prefix, then rebuild the trust store.
		split := "rm -f " + hostCAGlob + "; " +
			`awk '/-----BEGIN CERTIFICATE-----/{n++} {print > ("` + hostCADir + `/skrog-host-" n ".crt")}' ` + hostCABundle + "; " +
			"update-ca-certificates 2>&1"
		if out, err := p.wsl().Exec(ctx, opts.Distro, "root", "sh", "-c", split); err != nil {
			p.logger().Warn("installing host CAs failed", "error", err, "output", strings.TrimSpace(out))
		} else {
			p.logger().Info("imported host CA certificates into the engine trust store")
		}
	} else {
		// Off: remove everything Skrog added and refresh the bundle.
		p.wsl().Exec(ctx, opts.Distro, "root", "sh", "-c",
			"rm -f "+hostCAGlob+" "+hostCABundle+"; update-ca-certificates >/dev/null 2>&1 || true")
	}
	return nil
}

// applyEngineDefaults lands engineconfig.Defaults in the distro's daemon.json
// for keys the user has not set. Runs before dockerd launches; see Defaults for
// why each one exists.
func (p *Provisioner) applyEngineDefaults(ctx context.Context, opts Options) {
	m := &engineconfig.Manager{WSL: p.wsl(), Distro: opts.Distro}
	added, err := m.ApplyDefaults(ctx)
	if err != nil {
		p.logger().Warn("engine defaults not applied", "err", err)
		return
	}
	for _, k := range added {
		v, ok := engineconfig.Defaults[k]
		if !ok { // insecure-registries: loopback kept, not a default value
			v = "+" + strings.Join(engineconfig.LoopbackRegistries, ",")
		}
		p.logger().Info("engine default applied", "key", "engine."+k, "value", v)
	}
}

// applyCDISpecs writes or removes the CDI specs Skrog owns in the distro: the
// GPU vendor spec (#83), so `--device nvidia.com/gpu=all` gets the WSL GPU
// mounts; the vendor-neutral D3D12 spec (#583), so `--device skrog.dev/gpu=all`
// gets hardware OpenGL and video on any GPU; and the WSLg spec (#582), so
// `--device skrog.dev/gui=all` gets the display and audio sockets.
// Best-effort, like applyNetwork: a spec-write failure logs but never blocks
// the engine from coming up.
func (p *Provisioner) applyCDISpecs(ctx context.Context, opts Options) {
	v := opts.gpuVendor()
	if opts.GPUEnabled {
		if err := p.writeGPUSpecs(ctx, opts); err != nil {
			p.logger().Warn("could not install the GPU CDI spec", "error", err, "vendor", v)
		} else {
			p.logger().Info("GPU CDI spec installed", "path", v.SpecPath(), "vendor", v)
		}
	}
	if opts.GUIEnabled {
		if err := p.writeDistroFile(ctx, opts, gui.SpecPath, gui.Spec()); err != nil {
			p.logger().Warn("could not install the GUI CDI spec", "error", err)
		} else {
			p.logger().Info("GUI CDI spec installed", "path", gui.SpecPath)
		}
	}
	// Remove every spec that is not in use, so switching GPU vendors, or
	// turning GPU or GUI off, never leaves a stale kind behind that a container
	// could still select.
	//
	// One exec for all of them, not one per spec (#398). Each wsl round trip
	// is ~165 ms on a warm distro, and this runs on EVERY engine start — so a
	// loop was spending a third of a second per start on `rm -f` for files
	// that, on the overwhelming majority of machines, have never existed.
	stale := staleGPUSpecs(opts)
	if !opts.GUIEnabled {
		stale = append(stale, gui.SpecPath)
	}
	if len(stale) > 0 {
		p.wsl().Exec(ctx, opts.Distro, "root", append([]string{"rm", "-f"}, stale...)...)
	}
}

// staleGPUSpecs lists the GPU spec files that should not be in the distro:
// every vendor spec but the configured one, and the D3D12 spec too when GPU
// access is off. Every vendor gets the D3D12 spec, so it is never stale while
// GPU access is on.
func staleGPUSpecs(opts Options) []string {
	v := opts.gpuVendor()
	var stale []string
	for _, other := range gpu.Vendors() {
		if !other.HasComputeSpec() {
			continue // the D3D12 spec, decided below
		}
		if opts.GPUEnabled && other == v {
			continue
		}
		stale = append(stale, other.SpecPath())
	}
	if !opts.GPUEnabled {
		stale = append(stale, gpu.D3D12SpecPath)
	}
	return stale
}

// writeGPUSpecs writes the configured vendor's spec, when it has one, and the
// vendor-neutral D3D12 spec every vendor gets (#583).
func (p *Provisioner) writeGPUSpecs(ctx context.Context, opts Options) error {
	v := opts.gpuVendor()
	if v.HasComputeSpec() {
		if err := p.writeDistroFile(ctx, opts, v.SpecPath(), v.Spec()); err != nil {
			return err
		}
	}
	return p.writeDistroFileThen(ctx, opts, gpu.D3D12SpecPath, gpu.D3D12Spec(),
		gpu.D3D12WriteFixup(gpu.D3D12SpecPath))
}

// gpuVendor resolves the configured vendor, defaulting rather than failing: a
// bad value is refused by `config set`, and the engine must still start.
func (o Options) gpuVendor() gpu.Vendor {
	v, err := gpu.ParseVendor(o.GPUVendor)
	if err != nil {
		return gpu.DefaultVendor
	}
	return v
}

// GPUAvailable reports whether the engine distro can see the GPU: WSL's driver
// projection (/dev/dxg and the vendor's probe library) must be present.
// Host-side and cheap; boots nothing.
func (p *Provisioner) GPUAvailable(ctx context.Context, opts Options) bool {
	opts = opts.withDefaults()
	out, err := p.wsl().Exec(ctx, opts.Distro, "root", "sh", "-c",
		"[ -e "+gpu.DxgDevice+" ] && [ -e "+opts.gpuVendor().ProbeLib()+" ] && echo ok")
	return err == nil && strings.Contains(out, "ok")
}

// D3D12Available reports whether the Windows driver projects libd3d12.so, which
// the vendor-neutral device needs for hardware rendering (#583). Without it
// skrog.dev/gpu still starts containers, and Mesa falls back to software.
func (p *Provisioner) D3D12Available(ctx context.Context, opts Options) bool {
	opts = opts.withDefaults()
	out, err := p.wsl().Exec(ctx, opts.Distro, "root", "sh", "-c",
		"[ -e "+gpu.D3D12Lib+" ] && echo ok")
	return err == nil && strings.Contains(out, "ok")
}

// ConfigureGPU writes (enabled) or removes (disabled) the CDI specs in the
// distro immediately, removing any other vendor's spec as it goes. dockerd
// reads CDI specs dynamically, so no restart is needed.
func (p *Provisioner) ConfigureGPU(ctx context.Context, opts Options, enabled bool) error {
	opts = opts.withDefaults()
	opts.GPUEnabled = enabled
	if enabled {
		if err := p.writeGPUSpecs(ctx, opts); err != nil {
			return err
		}
	}
	_, err := p.wsl().Exec(ctx, opts.Distro, "root", append([]string{"rm", "-f"}, staleGPUSpecs(opts)...)...)
	return err
}

// GPUSpecInstalled reports whether the CDI specs are present in the distro: the
// vendor's own, when it has one, and the D3D12 spec.
func (p *Provisioner) GPUSpecInstalled(ctx context.Context, opts Options) bool {
	opts = opts.withDefaults()
	out, err := p.wsl().Exec(ctx, opts.Distro, "root", "sh", "-c",
		"[ -f "+opts.gpuVendor().SpecPath()+" ] && [ -f "+gpu.D3D12SpecPath+" ] && echo yes")
	return err == nil && strings.Contains(out, "yes")
}

// GPUHookInstalled reports whether nvidia-cdi-hook is present in the distro
// (#139). Its presence when dockerd starts is what makes moby route
// `docker run --gpus all` to the CDI spec; without it only
// `--device nvidia.com/gpu=all` works. Rootfs 29.7.2-4 and later ship it.
func (p *Provisioner) GPUHookInstalled(ctx context.Context, opts Options) bool {
	opts = opts.withDefaults()
	out, err := p.wsl().Exec(ctx, opts.Distro, "root", "sh", "-c",
		"command -v nvidia-cdi-hook >/dev/null 2>&1 && echo yes")
	return err == nil && strings.Contains(out, "yes")
}

// GUISockets reports which WSLg sockets the engine distro has (#582): one wsl
// round trip for all three. A zero value with an error means the distro could
// not be asked, which is different from "asked, and WSLg is not there".
func (p *Provisioner) GUISockets(ctx context.Context, opts Options) (gui.Sockets, error) {
	opts = opts.withDefaults()
	out, err := p.wsl().Exec(ctx, opts.Distro, "root", "sh", "-c", gui.ProbeScript())
	if err != nil {
		return gui.Sockets{}, err
	}
	return gui.ParseProbe(out), nil
}

// ConfigureGUI writes (enabled) or removes (disabled) the WSLg CDI spec in the
// distro immediately. dockerd reads CDI specs on every container create, so
// the change is live for the next `docker run` with no restart.
func (p *Provisioner) ConfigureGUI(ctx context.Context, opts Options, enabled bool) error {
	opts = opts.withDefaults()
	if enabled {
		return p.writeDistroFile(ctx, opts, gui.SpecPath, gui.Spec())
	}
	_, err := p.wsl().Exec(ctx, opts.Distro, "root", "rm", "-f", gui.SpecPath)
	return err
}

// MirrorReachable asks a registry mirror's /v2/ from inside the engine distro,
// where dockerd asks it (#576). The error is a failure to ask at all, distinct
// from asking and getting no answer, which is (false, why, nil).
func (p *Provisioner) MirrorReachable(ctx context.Context, opts Options, mirrorURL string) (bool, string, error) {
	opts = opts.withDefaults()
	out, err := p.wsl().Exec(ctx, opts.Distro, "root", "sh", "-c", regcache.ReachScript(mirrorURL))
	if err != nil {
		return false, "", err
	}
	ok, why := regcache.ParseReach(out)
	return ok, why, nil
}

// GUISpecInstalled reports whether the WSLg CDI spec is present in the distro.
func (p *Provisioner) GUISpecInstalled(ctx context.Context, opts Options) bool {
	opts = opts.withDefaults()
	out, err := p.wsl().Exec(ctx, opts.Distro, "root", "sh", "-c",
		"[ -f "+gui.SpecPath+" ] && echo yes")
	return err == nil && strings.Contains(out, "yes")
}

// writeDistroFile writes content to a path in the distro. The content is staged
// in a host temp file the distro reads over the /mnt automount, rather than
// passed as a shell argument — a full CA bundle is hundreds of KB, well past the
// command-line length limit.
func (p *Provisioner) writeDistroFile(ctx context.Context, opts Options, path string, content []byte) error {
	return p.writeDistroFileThen(ctx, opts, path, content, "")
}

// writeDistroFileThen is writeDistroFile followed by a shell command, then, run
// in the same exec once the copy succeeded, so a fixup costs no extra round trip.
func (p *Provisioner) writeDistroFileThen(ctx context.Context, opts Options, path string, content []byte, then string) error {
	tmp, err := os.CreateTemp(opts.StateDir, ".distrowrite-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}

	mnt, err := winpath.ToWSL(tmpName)
	if err != nil {
		return err
	}
	// Both paths reach the script as arguments, never spliced into it. The
	// temp file lives under the state dir, which is under the user's profile,
	// so a name like C:\Users\O'Brien used to end the quoting early and fail
	// every file this writes (proxy env, CA bundle, GPU specs).
	cmd := `mkdir -p "$(dirname "$2")" && cp "$1" "$2"`
	if then != "" {
		cmd += " && " + then
	}
	_, err = p.wsl().Exec(ctx, opts.Distro, "root", "sh", "-c", cmd, "sh", mnt, path)
	return err
}

// startPhases records where an engine start spent its time (#398).
//
// One line at the end rather than a line per phase, because the question it
// answers -- which phase is slow -- needs them side by side. #404 had to
// reconstruct this from the timestamps of three unrelated log lines, and a
// 1.2 s stretch of pure wsl.exe round-trip latency sat unnoticed in the gap
// between two of them for two releases. Anyone asking "where does a start go"
// should get the answer from one run, not from arithmetic on a log.
//
// At Info, and unapologetically: an engine start is a rare event, one line is
// cheap, and this is the number the project has been repeatedly wrong about.
type startPhases struct {
	began time.Time
	last  time.Time
	kv    []any
}

func newStartPhases() *startPhases {
	now := time.Now()
	return &startPhases{began: now, last: now}
}

// mark closes the phase that ends here.
func (s *startPhases) mark(name string) {
	now := time.Now()
	s.kv = append(s.kv, name, now.Sub(s.last).Round(time.Millisecond))
	s.last = now
}

// args returns the phases plus the total, for one log call.
func (s *startPhases) args() []any {
	return append(append([]any(nil), s.kv...), "total", time.Since(s.began).Round(time.Millisecond))
}

// ReapplyRunning re-applies the state a RUNNING engine does not own (#501).
//
// dockerd owns none of this: the in-distro agent is a separate process, the
// shared socket is a VM-level bind mount, and the binfmt_misc handlers are
// KERNEL state shared by every distro in the utility VM. Each can be gone
// while the engine itself is perfectly healthy -- a `wsl --shutdown` takes the
// handlers, and anything else on the machine can replace them.
//
// Both callers reach the same routine: StartEngine when it finds the engine
// already up, and the supervisor when it adopts one it did not start. The
// second is the case this was extracted for -- the supervisor only ever called
// StartEngine for a DOWN engine, so the repair below, which was written for
// "a supervisor that finds a healthy engine", was unreachable from it.
//
// Best-effort throughout, like the pieces it calls: none of them is fatal to a
// running engine.
func (p *Provisioner) ReapplyRunning(ctx context.Context, opts Options) error {
	opts = opts.withDefaults()
	p.ensureAgentSecret(ctx, opts)
	p.startAgent(ctx, opts)
	p.shareEngineSocket(ctx, opts)
	// Kernel routing state, like the emulation handlers below: WSL owns the
	// rules around it and can rebuild them, so re-assert it here too (#592).
	p.applyLoopbackReplies(ctx, opts)
	// Only the emulation result is returned, and that is deliberate rather than
	// lazy. The agent and the socket share degrade visibly and recoverably -- a
	// slower transport, a share another distro can redo. A binfmt_misc handler
	// that did not register degrades INVISIBLY: the setting still reads back,
	// nothing in the status output changes, and the only symptom is an exec
	// format error that looks like a broken image. That one the supervisor
	// should say out loud.
	//
	// Returning nil unconditionally, as the first version did, made the
	// caller's warning unreachable -- so the silent failure this whole change
	// exists to fix stayed silent.
	return p.applyEmulation(ctx, opts)
}

// StartEngine launches dockerd and waits for its socket.
func (p *Provisioner) StartEngine(ctx context.Context, opts Options) error {
	opts = opts.withDefaults()

	ph := newStartPhases()

	if running, _ := p.engineRunning(ctx, opts); running {
		p.logger().Info("engine already running", "distro", opts.Distro)
		// Reported, not fatal: the engine IS running and usable, and refusing
		// the start over an optional handler would be the worse answer. The
		// supervisor gets the error too and says so in its own log (#501).
		if err := p.ReapplyRunning(ctx, opts); err != nil {
			p.logger().Warn("engine is running but some of its settings could not be re-applied",
				"error", err)
		}
		ph.mark("alreadyRunning")
		p.logger().Info("engine start phases", ph.args()...)
		return nil
	}
	ph.mark("probe")

	// Corporate-network config is applied before launch and sourced by the
	// dockerd command, so proxy env and trusted CAs are in place for the very
	// first registry pull (#62).
	if err := p.applyNetwork(ctx, opts); err != nil {
		// WSL cannot run anything in the distro (#609). Every later step
		// would fail the same way and the socket wait would sit out its whole
		// timeout for a daemon that cannot start; stop here and say why.
		ph.mark("vmUnavailable")
		p.logger().Info("engine start phases", ph.args()...)
		return fmt.Errorf("WSL cannot run the %s distro: %w", opts.Distro, err)
	}
	p.applyLoopbackReplies(ctx, opts)

	// GPU and GUI CDI specs, likewise applied before launch so the engine picks
	// them up on startup and a rootfs re-import keeps them (#83, #582).
	p.applyCDISpecs(ctx, opts)

	// QEMU interpreters for foreign architectures (#462). Before launch so a
	// container started immediately afterwards already has them. Logged, never
	// fatal: an engine that starts without emulation is still an engine.
	if err := p.applyEmulation(ctx, opts); err != nil {
		p.logger().Warn("foreign-architecture containers will not run", "error", err)
	}

	// Engine defaults Skrog holds an opinion on (engineconfig.Defaults), for
	// installs whose daemon.json predates them. Only absent keys are written,
	// and only after `dockerd --validate` accepts the result; a failure here
	// is logged, not fatal -- the engine must still come up.
	p.applyEngineDefaults(ctx, opts)
	ph.mark("prelaunch")

	// The files of integrated distros that containers use, before dockerd can
	// start those containers. A distro that will not boot must not hold the
	// engine up for long; GuardScript below deals with one left out.
	p.restoreDistroMounts(ctx, opts)
	ph.mark("distroMounts")

	// These four stay SERIAL, and that is a measured decision rather than an
	// oversight (#398).
	//
	// Running them concurrently looks like the obvious win -- four wsl round
	// trips at ~165 ms each on a warm distro -- and it is worth nothing. The
	// engine is started from a TERMINATED distro, so the first exec of the
	// four pays the distro boot and the other three queue behind it inside
	// WSL: the cost is one boot, not four latencies. Measured over four
	// paired runs on the reporter's machine, concurrency moved a 4.23 s start
	// to 4.38 s -- slightly worse, from the extra goroutines, and inside the
	// noise either way. The phase log below is what showed it: `prelaunch`
	// stayed at ~880 ms with and without.

	p.logger().Info("starting dockerd", "distro", opts.Distro)
	// Output goes to a log inside the distro; the caller gets it via
	// `skrog logs` rather than having it interleaved here.
	if _, err := p.wsl().Start(ctx, opts.Distro, "root",
		"sh", "-c", integrate.GuardScript+"; [ -f /etc/skrog/network.env ] && . /etc/skrog/network.env; dockerd >>/var/log/dockerd.log 2>&1"); err != nil {
		return fmt.Errorf("launching dockerd: %w", err)
	}
	ph.mark("launch")

	// The agent starts ALONGSIDE the wait for dockerd's socket, not before it
	// (#398).
	//
	// These two are ~430 ms of wsl round trips, and they used to sit on the
	// critical path between launching dockerd and starting to wait for it --
	// while dockerd was already busy taking ~2.9 s to come up. That is 430 ms
	// of a ~4.3 s start spent doing nothing but delaying the first probe.
	//
	// Safe to overlap because the agent does not need dockerd: it is a
	// separate in-distro process that dials the engine socket per connection,
	// and nothing uses it until StartEngine has returned. It is still fully
	// started before that return -- the wait below is joined on every exit
	// path -- so a caller cannot observe a half-started agent.
	agentDone := make(chan struct{})
	go func() {
		defer close(agentDone)
		defer func() {
			if r := recover(); r != nil {
				// The agent is never fatal by design (see agentStartCmd); a
				// panic must not become fatal by moving to a goroutine, where
				// it would take the supervisor's whole process down.
				p.logger().Error("starting the engine agent panicked; "+
					"falling back to the socat transport", "panic", r)
			}
		}()
		p.ensureAgentSecret(ctx, opts)
		p.startAgent(ctx, opts)
	}()
	waitForAgent := func() {
		<-agentDone
		ph.mark("agent")
	}

	deadline := time.Now().Add(opts.StartTimeout)
	for time.Now().Before(deadline) {
		if running, _ := p.engineRunning(ctx, opts); running {
			p.logger().Info("engine socket is up", "distro", opts.Distro)
			ph.mark("dockerdReady")
			waitForAgent()
			// Shared only once the socket exists: a bind mount of a missing
			// file cannot be made, and the share is re-done on every start
			// because the previous engine's bind went stale with it.
			p.shareEngineSocket(ctx, opts)
			ph.mark("shareSocket")
			p.logger().Info("engine start phases", ph.args()...)
			return nil
		}
		select {
		case <-ctx.Done():
			waitForAgent()
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	waitForAgent()

	// The phase line goes out on the FAILURE path too. This is the run where
	// "where did the start go" is actually being asked, and the first version
	// logged phases only on success -- so the one timing breakdown anybody
	// needed was the one never printed.
	ph.mark("timedOut")
	p.logger().Info("engine start phases", ph.args()...)

	// Include the daemon's own last words; without them this is undiagnosable.
	log, _ := p.wsl().Exec(ctx, opts.Distro, "root", "tail", "-30", "/var/log/dockerd.log")
	return fmt.Errorf("dockerd did not create %s within %s. Last log lines:\n%s",
		EngineSocket, opts.StartTimeout, log)
}

// distroMountsTimeout bounds restoreDistroMounts; a cold distro boots in a few
// seconds.
const distroMountsTimeout = 30 * time.Second

// restoreDistroMounts puts back what `wsl --shutdown` took: the binds that
// show gated distros' files to the engine (#656).
func (p *Provisioner) restoreDistroMounts(ctx context.Context, opts Options) {
	ctx, cancel := context.WithTimeout(ctx, distroMountsTimeout)
	defer cancel()
	m := &integrate.Mounts{Manager: &integrate.Manager{WSL: p.wsl(), StateDir: opts.StateDir, Logger: p.logger()}}
	m.Restore(ctx, opts.Distro)
}

// SharedSocketPath is where the engine socket is bind-mounted for other WSL
// distros (#42): /mnt/wsl is a tmpfs shared VM-wide across every distro, and a
// bind mount of the socket file shares the live inode, which a symlink cannot
// (it would resolve in the reader's own namespace, where /var/run/docker.sock
// does not exist). Namespaced by distro name so a second install — the e2e
// suite runs one beside a real install — shares its own socket, not a
// collision.
func SharedSocketPath(distro string) string {
	return "/mnt/wsl/" + distro + "/docker.sock"
}

// shareEngineSocket publishes the engine socket at SharedSocketPath when a
// distro is integrated with `wsl-integrate --raw-socket`, and withdraws it
// otherwise (#656). The default, gated integration reaches the engine
// through skrog.exe and the supervisor's pipe; a share nothing needs would
// only be a way around the policy gate and the audit log for every process
// in every one of the user's distros.
//
// Best-effort: its failure must not fail an engine start. The path travels as a positional
// parameter, never spliced into the script, so a hostile distro name cannot
// inject shell. A stale share from a previous engine run (the bind outlives
// the distro in the VM's tmpfs) is unmounted first.
//
// The socket is chmod'd 0666 so the *ordinary* user in an integrated distro
// can reach it — dockerd creates it 0660 root:root, and UIDs/groups do not
// map reliably across distros, so group-based access is unreliable where a
// world bit is not. This does not widen the trust boundary: the engine is
// already reachable by any process in the user's Windows session through the
// named pipe, and /mnt/wsl is shared only among that user's own distros in
// their own utility VM. chmod targets the shared inode, so the engine's own
// /var/run/docker.sock (which only root touches inside the engine distro) is
// affected too, which is immaterial there.
func (p *Provisioner) shareEngineSocket(ctx context.Context, opts Options) {
	if !p.shareWanted(opts) {
		p.unshareEngineSocket(ctx, opts)
		return
	}
	const script = `dir=$(dirname "$1") && mkdir -p "$dir" && ` +
		`{ umount "$1" 2>/dev/null || true; } && rm -f "$1" && touch "$1" && ` +
		`mount --bind /var/run/docker.sock "$1" && chmod 0666 "$1"`
	if _, err := p.wsl().Exec(ctx, opts.Distro, "root",
		"sh", "-c", script, "sh", SharedSocketPath(opts.Distro)); err != nil {
		p.logger().Debug("engine socket not shared to /mnt/wsl", "error", err)
	}
}

// shareWanted is whether any recorded integration uses the raw socket. An
// integration recorded before transports were (#656) counts as raw, which is
// what it is. A record that cannot be read shares rather than not: failing
// closed would break docker in a raw-integrated distro over a state-file
// problem, while failing open only keeps the behaviour of every release
// before this one.
func (p *Provisioner) shareWanted(opts Options) bool {
	if opts.StateDir == "" {
		return true
	}
	raw, err := (&integrate.Manager{StateDir: opts.StateDir}).RawCount()
	if err != nil {
		p.logger().Warn("cannot read integrations; sharing the engine socket as before", "error", err)
		return true
	}
	return raw > 0
}

// unshareEngineSocket withdraws the share, and gives the engine's own socket
// back its 0660: the share's chmod went to that same inode. A no-op when
// there is nothing shared.
func (p *Provisioner) unshareEngineSocket(ctx context.Context, opts Options) {
	const script = `[ -e "$1" ] || exit 0; umount "$1" 2>/dev/null; rm -f "$1"; ` +
		`rmdir "$(dirname "$1")" 2>/dev/null; chmod 0660 /var/run/docker.sock 2>/dev/null; true`
	if _, err := p.wsl().Exec(ctx, opts.Distro, "root",
		"sh", "-c", script, "sh", SharedSocketPath(opts.Distro)); err != nil {
		p.logger().Debug("could not withdraw the /mnt/wsl share", "error", err)
	}
}

// SyncSocketShare applies the share decision now, for `wsl-integrate` after it
// changes an integration: publishing for a new raw-socket integration,
// withdrawing after the last one goes. Only on a running engine, since exec
// would boot a stopped one (#82); the next start decides anyway.
func (p *Provisioner) SyncSocketShare(ctx context.Context, opts Options) {
	opts = opts.withDefaults()
	if running, err := p.engineRunning(ctx, opts); err != nil || !running {
		return
	}
	p.shareEngineSocket(ctx, opts)
}

// agentBinaries are the in-distro agent's names, newest first.
//
// The rename from Hawser to Skrog (#1) renamed the binary the rootfs build
// produces, but a published rootfs tarball is immutable and its checksum is
// pinned in this build's manifest — so every already-installed engine, and
// every rootfs cut before the rename, still carries `hawser-agent`. Looking
// only for the new name would have found nothing on those, and because
// agentStartCmd is deliberately never fatal, the failure would have been
// silent: no agent, no vsock, and the bridge quietly falling back to socat at
// ~165 ms per connection instead of ~0.6 ms.
//
// Drop the old name once the manifest's oldest published rootfs ships the new
// one, and not before.
var agentBinaries = []string{"skrog-agent", "hawser-agent"}

// agentStartCmd is what launches the agent (#40), guarded three ways: a
// rootfs that predates the agent has nothing to start (the socat relay stays
// the transport), an agent already running must not be doubled, and `exec`
// keeps the process tree flat. Never fatal by design — the engine is fully
// usable without the vsock path.
//
// The agent's -socket is passed explicitly as EngineSocket (#92): both
// transports must target the same engine socket. A host-side `--socket`
// override on `skrog proxy` steers only the socat fallback and cannot reach
// the agent (which runs in-distro and connects to dockerd's real socket
// there), so binding the agent to the same constant keeps the two from
// silently diverging.
func agentStartCmd() string {
	var b strings.Builder
	for _, bin := range agentBinaries {
		fmt.Fprintf(&b, "if command -v %s >/dev/null 2>&1; then "+
			"pgrep -x %s >/dev/null 2>&1 && exit 0; "+
			"exec %s -socket %s -secret-file %s >>/var/log/%s.log 2>&1; fi; ",
			bin, bin, bin, EngineSocket, DistroAgentSecret, bin)
	}
	b.WriteString("exit 0")
	return b.String()
}

func (p *Provisioner) startAgent(ctx context.Context, opts Options) {
	if _, err := p.wsl().Start(ctx, opts.Distro, "root", "sh", "-c", agentStartCmd()); err != nil {
		p.logger().Debug("agent not started", "error", err)
	}
}

// AgentSecretPath is where the host copy of the per-install agent secret lives
// (#81); the dialer reads it to authenticate the agent.
func AgentSecretPath(stateDir string) string {
	return filepath.Join(stateDir, "agent-secret")
}

// agentSecretScript generates the secret inside the distro on first run and
// prints it. Generating in-distro (from /dev/urandom) keeps the secret out of
// any process argv; the value crosses only the wsl.exe stdout pipe, host to
// distro, within the user's own session.
// DistroAgentSecret is where the secret lives inside the distro.
//
// It is passed to the agent explicitly (see agentStartCmd) rather than left to
// the agent's own default, because the default moved with the rename: an agent
// built before it defaults to /etc/hawser/agent-secret, and rootfs 29.7.2 --
// still a live target for `--engine-version` and `engine rollback` -- ships
// exactly that agent. The host would write the secret here, demand the
// authenticated handshake, and the agent would look somewhere else, find
// nothing, offer v1, and be refused as a downgrade. Silently, because
// startAgent is never fatal: no vsock, socat at ~165ms per connection instead
// of ~0.6ms (#239).
//
// Both the old and the new agent accept -secret-file, so naming it is enough;
// only the default differs.
const (
	distroConfDir     = "/etc/skrog"
	DistroAgentSecret = distroConfDir + "/agent-secret"
)

const agentSecretScript = `f=` + DistroAgentSecret + `; ` +
	`[ -s "$f" ] || { mkdir -p ` + distroConfDir + ` && umask 077 && ` +
	`head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n' > "$f"; }; cat "$f"`

// ensureAgentSecret makes the agent's vsock handshake mutually authenticated
// (#81): a per-install secret lives root-only in the distro and user-only on
// the host, so a sibling distro squatting the vsock port cannot prove itself.
// Best-effort — a failure leaves both ends on the pre-#81 handshake rather
// than breaking the engine — and idempotent: the secret is generated once and
// reused, so agent and dialer always agree.
//
// Gated on the agent supporting auth: a /1 agent (an older rootfs) would
// answer the unauthenticated handshake, which a secret-holding host refuses as
// a downgrade — so against such a rootfs we provision no secret and remove any
// stale one, keeping the vsock path working rather than forcing socat.
func (p *Provisioner) ensureAgentSecret(ctx context.Context, opts Options) {
	hostPath := AgentSecretPath(opts.StateDir)

	ver, err := p.wsl().Exec(ctx, opts.Distro, "root", "sh", "-c",
		"skrog-agent -version 2>/dev/null || hawser-agent -version 2>/dev/null || true")
	if err != nil {
		// The probe did not run -- WSL could not start the distro, say. That
		// is no evidence about the agent, and removing the secret on it cost
		// every later connection the fast path (#611): the next supervisor
		// read no secret and refused the /2 agent's banner. Keep what is there.
		p.logger().Debug("agent version probe failed; leaving the agent secret as it is", "error", err)
		return
	}
	if !strings.Contains(ver, "skrog-agent/2") && !strings.Contains(ver, "hawser-agent/2") {
		// No auth-capable agent: ensure the host holds no secret, so the
		// dialer uses the v1 handshake this agent understands.
		os.Remove(hostPath)
		return
	}

	out, err := p.wsl().Exec(ctx, opts.Distro, "root", "sh", "-c", agentSecretScript)
	if err != nil {
		p.logger().Debug("agent auth secret not provisioned; using the unauthenticated handshake", "error", err)
		return
	}
	secret := strings.TrimSpace(out)
	if secret == "" {
		return
	}
	if b, err := os.ReadFile(hostPath); err == nil && strings.TrimSpace(string(b)) == secret {
		return // already mirrored
	}
	if err := os.MkdirAll(opts.StateDir, 0o755); err != nil {
		p.logger().Debug("cannot mirror agent secret to host", "error", err)
		return
	}
	tmp := hostPath + ".tmp"
	if err := os.WriteFile(tmp, []byte(secret+"\n"), 0o600); err != nil {
		p.logger().Debug("cannot write host agent secret", "error", err)
		return
	}
	if err := os.Rename(tmp, hostPath); err != nil {
		os.Remove(tmp)
		p.logger().Debug("cannot commit host agent secret", "error", err)
	}
}

// enginePing asks dockerd itself, over its socket, using only what the rootfs
// already ships (socat): a stale socket file left by a crashed dockerd must
// read as DOWN, not up (#82 — `test -S` said "running" forever after an
// OOM-kill, so the supervisor never repaired and status lied).
//
// `|| true` is load-bearing (#468). Without it, socat exits non-zero whenever
// dockerd is not listening -- a missing socket, a refused connection -- and
// that non-zero exit reaches engineRunning as an ERROR rather than as the
// answer "no".
//
// Those are not the same, and since #437 the supervisor treats them very
// differently: it skips the tick entirely on a probe error, on the reasoning
// that "cannot tell" must not cause it to start an engine that is probably
// already running. Correct reasoning, applied to a value that was lying.
// "dockerd is not listening" IS the answer, definitively, and it was arriving
// dressed as "I could not ask".
//
// The effect was that the supervisor stopped repairing a dead engine whenever
// the distro stayed up -- which is its whole job, and the exact case this
// comment has claimed to handle since #82. It surfaced through a snapshot
// restore, the one routine path that reliably produces distro-up/dockerd-down,
// and it sat behind a stage that had never run in CI.
//
// With `|| true` the shell exits 0, the output carries no "200 OK", and the
// probe answers (false, nil): down, definitely, ask again next tick. A real
// inability to ask -- the distro gone, wsl.exe failing, the exec timing out --
// still errors, because those never reach the shell at all.
const enginePing = `printf 'GET /_ping HTTP/1.1\r\nHost: skrog\r\nConnection: close\r\n\r\n'` +
	` | socat -t 2 - UNIX-CONNECT:` + EngineSocket + ` || true`

func (p *Provisioner) engineRunning(ctx context.Context, opts Options) (bool, error) {
	// Never exec into the distro without knowing it is already running:
	// wsl.exe BOOTS a stopped distro to run the command (#82), so a health
	// probe against an idle-stopped engine would revive the distro/VM every
	// few seconds and defeat the RAM reclaim idle-stop exists for. Listing is
	// a pure host-side query.
	distros, err := p.wsl().List(ctx)
	if err != nil {
		return false, err
	}
	alive := false
	for _, d := range distros {
		if d.Name == opts.Distro && strings.EqualFold(d.State, "Running") {
			alive = true
			break
		}
	}
	if !alive {
		return false, nil
	}

	out, err := p.wsl().Exec(ctx, opts.Distro, "root", "sh", "-c", enginePing)
	if err != nil {
		return false, err
	}
	return strings.Contains(out, "200 OK"), nil
}

// Uninstall removes the distro and Skrog's own state, and nothing else.
//
// Best-effort by design: a partially installed machine must still come clean,
// so a missing distro or absent state directory is not an error. Errors are
// collected and reported together.
func (p *Provisioner) Uninstall(ctx context.Context, opts Options) error {
	target, err := p.UninstallTarget(ctx, opts)
	if err != nil {
		// Refused before touching anything: the distro is not provably ours.
		return err
	}
	opts = opts.withDefaults()
	opts.Distro, opts.DataDir = target.Distro, target.DataDir

	// Kernel-wide state Skrog registered, removed while there is still a
	// distro to run the removal in (#462). "Nothing left behind" has to
	// include the handlers, because they outlive the distro and change how
	// every other distro on the machine executes foreign binaries.
	p.RemoveEmulation(ctx, opts)

	var errs []error

	distros, err := p.wsl().List(ctx)
	if err != nil {
		errs = append(errs, fmt.Errorf("listing distros: %w", err))
	}
	registered := false
	for _, d := range distros {
		if d.Name == opts.Distro {
			registered = true
		}
	}

	if registered {
		// Clear the /mnt/wsl share first, while the distro can still run a
		// command: after unregister the dead socket file would sit in the
		// VM's shared tmpfs until the next VM restart. Best-effort — a
		// stopped distro would be booted just to clean a tmpfs entry.
		const unshare = `umount "$1" 2>/dev/null; rm -rf "$(dirname "$1")"`
		p.wsl().Exec(ctx, opts.Distro, "root",
			"sh", "-c", unshare, "sh", SharedSocketPath(opts.Distro))

		p.logger().Info("terminating distro", "distro", opts.Distro)
		if err := p.wsl().Terminate(ctx, opts.Distro); err != nil {
			// Not fatal: unregister stops it anyway.
			p.logger().Warn("terminate failed, continuing", "error", err)
		}
		p.logger().Info("unregistering distro", "distro", opts.Distro)
		if err := p.wsl().Unregister(ctx, opts.Distro); err != nil {
			errs = append(errs, fmt.Errorf("unregistering %s: %w", opts.Distro, err))
		}
	} else {
		p.logger().Info("distro not registered, nothing to unregister", "distro", opts.Distro)
	}

	// Only what Skrog created. The data dir can be any folder the user named
	// (install --data-dir, skrog.yaml, relocate), D:\ included, so it is
	// never removed wholesale: the VHDX WSL put there goes, and the folder
	// follows only if that left it empty (#646).
	//
	// When the distro could not be listed or unregistered, nothing is
	// removed: the VHDX still backs a registered distro, and the manifest is
	// what lets a second `skrog uninstall` find it again.
	if len(errs) > 0 {
		return fmt.Errorf("uninstall stopped before removing files: %w", errsJoin(errs))
	}
	if err := removeDataDir(opts.DataDir); err != nil {
		errs = append(errs, err)
	}
	if err := os.Remove(p.manifestPath(opts)); err != nil && !os.IsNotExist(err) {
		errs = append(errs, fmt.Errorf("removing manifest: %w", err))
	}

	if len(errs) > 0 {
		return fmt.Errorf("uninstall completed with errors: %w", errsJoin(errs))
	}
	return nil
}

// UninstallSource says how an uninstall chose the distro it removes.
type UninstallSource string

const (
	// FromManifest: the install's own record named it.
	FromManifest UninstallSource = "manifest"
	// FromFlag: the caller named it explicitly (--distro, or a named engine).
	FromFlag UninstallSource = "flag"
	// FromDefault: nothing named it; the default name was checked against
	// where its disk lives.
	FromDefault UninstallSource = "default"
)

// UninstallTarget is what an uninstall of a set of Options would remove.
type UninstallTarget struct {
	Distro  string
	DataDir string
	Source  UninstallSource
}

// ForeignDistroError refuses an uninstall that would otherwise unregister a
// distro found only by the default name, whose disk is not where this state
// directory would have put it: another install's engine (#610).
type ForeignDistroError struct {
	Distro   string
	BasePath string // empty when it could not be read
	DataDir  string
	StateDir string
	Cause    error // why BasePath is empty, if it is
}

func (e *ForeignDistroError) Error() string {
	where := e.BasePath
	if where == "" {
		where = fmt.Sprintf("unknown (%v)", e.Cause)
	}
	return fmt.Sprintf("no install is recorded in %s, and the distro %s is not this state directory's: "+
		"its disk is in %s, not %s. Refusing to unregister it; pass --distro %s to remove it by name",
		e.StateDir, e.Distro, where, e.DataDir, e.Distro)
}

// UninstallTarget resolves the distro and data directory an uninstall would
// remove, and refuses when the only reason to pick a distro is its name.
//
// The manifest names the distro when there is one. An explicit opts.Distro is
// honoured as given. Otherwise the default name is a guess, and until #610 the
// guess was acted on: `uninstall --state-dir <a dir with no manifest>` -- an
// interrupted install, or the e2e suite's cleanup after its own uninstall --
// unregistered whatever distro was called skrog-engine, which on a developer's
// machine is their real engine. The guess is now kept only when that distro's
// disk is in the data directory this uninstall would use, which is true of a
// half-finished install of this state dir (import precedes the manifest) and
// of no other install.
func (p *Provisioner) UninstallTarget(ctx context.Context, opts Options) (UninstallTarget, error) {
	explicit := opts.Distro != ""
	opts = opts.withDefaults()
	t := UninstallTarget{Distro: opts.Distro, DataDir: opts.DataDir, Source: FromDefault}

	if m, err := p.ReadManifest(opts); err == nil && m.Distro != "" {
		t.Distro, t.Source = m.Distro, FromManifest
		if m.DataDir != "" {
			t.DataDir = m.DataDir
		}
		return t, nil
	}
	if explicit {
		t.Source = FromFlag
		return t, nil
	}

	// Only a registered distro can be destroyed; an absent one leaves nothing
	// to prove, and the state-dir cleanup goes ahead as it always has.
	distros, err := p.wsl().List(ctx)
	if err != nil {
		return t, nil // Uninstall reports the listing error and unregisters nothing.
	}
	registered := false
	for _, d := range distros {
		if strings.EqualFold(d.Name, t.Distro) {
			registered = true
		}
	}
	if !registered {
		return t, nil
	}

	basePath := p.DistroBasePath
	if basePath == nil {
		basePath = wsl.DistroBasePath
	}
	bp, err := basePath(t.Distro)
	if err == nil && samePath(bp, t.DataDir) {
		return t, nil
	}
	return t, &ForeignDistroError{
		Distro: t.Distro, BasePath: bp, DataDir: t.DataDir, StateDir: opts.StateDir, Cause: err,
	}
}

// samePath compares two Windows directory paths the way the filesystem does:
// case-insensitively, ignoring a trailing separator and the \\?\ prefix.
func samePath(a, b string) bool {
	norm := func(s string) string {
		s = strings.TrimPrefix(s, `\\?\`)
		return filepath.Clean(s)
	}
	return strings.EqualFold(norm(a), norm(b))
}

func errsJoin(errs []error) error {
	msg := ""
	for i, e := range errs {
		if i > 0 {
			msg += "; "
		}
		msg += e.Error()
	}
	return fmt.Errorf("%s", msg)
}

func (p *Provisioner) manifestPath(opts Options) string {
	return filepath.Join(opts.withDefaults().StateDir, "manifest.json")
}

func (p *Provisioner) writeManifest(opts Options, m *Manifest) error {
	path := p.manifestPath(opts)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("creating state dir: %w", err)
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding manifest: %w", err)
	}
	// Atomic write (#93): a crash mid-write left a truncated manifest.json,
	// after which ReadManifest errors and the supervisor exits "no install
	// found" until a reinstall. Temp-plus-rename means a reader sees either
	// the old file or the whole new one, never a partial.
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return fmt.Errorf("writing manifest: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("committing manifest: %w", err)
	}
	return nil
}

// ReadManifest returns what a previous install recorded.
func (p *Provisioner) ReadManifest(opts Options) (*Manifest, error) {
	b, err := os.ReadFile(p.manifestPath(opts))
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("parsing manifest: %w", err)
	}
	// An install made before the move to the wslkit organisation recorded a
	// URL that only resolves through GitHub's redirect (#212). Correcting it
	// here means every reader — `engine rollback`, which re-fetches from this
	// exact URL, above all — stops depending on that redirect. The file on
	// disk is rewritten by the next manifest write; nothing needs migrating
	// for behaviour to be right in the meantime.
	m.RootfsURL, _ = CanonicalRootfsURL(m.RootfsURL)
	return &m, nil
}

// DistroRunning reports whether the engine's distro is running, apart from
// whether dockerd answers in it (#518). A listing only -- never an exec, which
// would boot the distro it asks about (#82). An error means "cannot tell", and
// the supervisor treats that as a crash to repair rather than a stop to honour.
func (p *Provisioner) DistroRunning(ctx context.Context, opts Options) (bool, error) {
	opts = opts.withDefaults()
	distros, err := p.wsl().List(ctx)
	if err != nil {
		return false, err
	}
	for _, d := range distros {
		if d.Name == opts.Distro {
			return strings.EqualFold(d.State, "Running"), nil
		}
	}
	// Not listed at all is not "stopped on purpose": an unregistered distro is
	// a broken install, and the start path is what says so loudly.
	return false, fmt.Errorf("distro %q is not registered", opts.Distro)
}

// EngineRunning reports whether the engine socket answers inside the distro.
func (p *Provisioner) EngineRunning(ctx context.Context, opts Options) bool {
	opts = opts.withDefaults()
	running, _ := p.engineRunning(ctx, opts)
	return running
}

// EngineRunningErr is EngineRunning without the lie that a failed probe means
// a stopped engine (#437).
//
// Collapsing the error into false is right for a `waitFor` poll, which is what
// most callers are: they are asking "is it up YET", and "cannot tell" and "not
// yet" both mean keep waiting. It is wrong for the supervisor, whose next move
// after seeing false is to START the engine — so a probe that merely failed
// would have it start one that is probably already running.
//
// Same probe, both answers kept. Use this where the difference matters.
func (p *Provisioner) EngineRunningErr(ctx context.Context, opts Options) (bool, error) {
	return p.engineRunning(ctx, opts.withDefaults())
}

// StopEngine terminates the engine's own distro — and nothing else. This is
// the only stop primitive Skrog has on purpose: `wsl --shutdown` stops every
// distro on the machine, including Docker Desktop's and the user's own, and is
// never called (PLAN §02; the coexistence note on #35).
func (p *Provisioner) StopEngine(ctx context.Context, opts Options) error {
	opts = opts.withDefaults()

	// Emulation handlers go BEFORE the distro does, and unconditionally (#462).
	//
	// Before, because they are kernel state: terminating the distro does not
	// clear them, and with the F flag the interpreter is already loaded into
	// the kernel, so they keep working with nothing behind them. Once the
	// distro is gone there is nowhere left to run the deregistration from.
	//
	// Unconditionally, rather than only when emulation is configured, because
	// the case that matters is the one where it is NOT: someone who turns the
	// key off and stops the engine should get their kernel back. Checking the
	// current setting would clean up in every case except that one.
	//
	// The cost is one wsl round trip on stop. #398 is about how long START
	// takes; nobody is waiting on a stop, and the alternative is leaving a
	// machine-wide change behind after Skrog stopped running.
	p.RemoveEmulation(ctx, opts)

	p.logger().Info("terminating distro", "distro", opts.Distro)
	return p.wsl().Terminate(ctx, opts.Distro)
}

// SaveManifest persists an updated install manifest. Exported for `skrog
// engine upgrade` (#65), which changes what is installed without reinstalling:
// the record of which engine is in the distro, and which one to roll back to,
// has to move with it.
func (p *Provisioner) SaveManifest(opts Options, m *Manifest) error {
	return p.writeManifest(opts.withDefaults(), m)
}

// verifyRootfsSignature checks the rootfs against the Sigstore signature the
// release workflow published beside it (#147).
//
// It refuses rather than warns: verification was asked for, and an install that
// says "could not verify, carrying on" is the failure this exists to prevent.
// The two "cannot check" cases get their own messages, because "no verifier
// installed" and "this release was never signed" need different actions.
func (p *Provisioner) verifyRootfsSignature(ctx context.Context, opts Options, tarball string) error {
	v := &rootfsverify.Verifier{
		Fetch:   p.fetcher(),
		Repo:    signingRepo,
		TempDir: opts.rootfsCacheDir(),
	}
	res, err := v.Verify(ctx, opts.RootfsURL, tarball)
	switch {
	case errors.Is(err, rootfsverify.ErrNoVerifier):
		return fmt.Errorf("%w.\n"+
			"  install.verify-signature is on, and verification needs cosign on PATH:\n"+
			"    winget install sigstore.cosign   (or see https://docs.sigstore.dev)\n"+
			"  Turn it off with `skrog config set install.verify-signature off` to install\n"+
			"  on the SHA-256 pin alone, which is always enforced", err)
	case err != nil:
		var nm *rootfsverify.ErrNoMaterial
		if errors.As(err, &nm) {
			return fmt.Errorf("%w.\n"+
				"  Releases from before signing was added (and rootfs images you built\n"+
				"  yourself) carry no signature. The SHA-256 pin still applies; turn the\n"+
				"  check off with `skrog config set install.verify-signature off` to\n"+
				"  install this one", err)
		}
		return err
	}
	p.logger().Info("rootfs signature verified", "digest", res.Digest, "identity", res.SignedBy)
	return nil
}

// signingRepo is the repository whose release workflow signs the rootfs. A
// signature made by any other repository's workflow -- a fork's included -- is
// rejected, so this is a trust anchor and not a convenience.
const signingRepo = "wslkit/skrog"

// BackendName is the manifest's backend, resolving the empty value every
// install written before #335 carries.
//
// A nil receiver reports the distro backend too: callers reach this from a
// manifest that may not have loaded, and "no manifest" has never meant
// anything else.
func (m *Manifest) BackendName() string {
	if m == nil || m.Backend == "" {
		return BackendDistro
	}
	return m.Backend
}

// EngineRefOrDerived is the installed engine's ref -- "29.8.1-3" -- from the
// recorded field when there is one, derived from the rootfs URL when there is
// not (#484).
//
// Installs made before EngineRef existed, and installs made with an explicit
// --rootfs-url, have no recorded ref. Deriving it from the asset name answers
// most of those; when even that cannot, the bare engine version is the honest
// answer rather than a guess.
//
// A nil receiver reports "", for the same reason BackendName tolerates one:
// callers reach this from a manifest that may not have loaded.
func (m *Manifest) EngineRefOrDerived() string {
	if m == nil {
		return ""
	}
	if m.EngineRef != "" {
		return m.EngineRef
	}
	return release.RefFromURL(m.EngineVersion, m.RootfsURL)
}

// IsLegacySession reports whether this manifest was written by an install
// using the backend removed in #451.
//
// Such an install cannot be served: the code that talked to that engine is
// gone. It can only be uninstalled and replaced, and the point of detecting
// it is to say exactly that.
func (m *Manifest) IsLegacySession() bool { return m.BackendName() == backendLegacySession }

// DistroAddress returns the engine distro's IPv4 address on its default
// interface (#508).
//
// Under WSL2 NAT this is what Windows can reach the distro on directly --
// measured: a published port answers on it while binding only 127.0.0.1 on the
// Windows side. It is reassigned on every distro start, so callers must treat
// the answer as perishable rather than caching it.
//
// Not gated on the engine being up, because the distro can be running with a
// dead dockerd and the address is still the distro's. It IS an exec, so a
// caller must already know the distro is running (#82: exec boots a stopped
// distro, and nothing in this package may do that by accident).
func (p *Provisioner) DistroAddress(ctx context.Context, opts Options) (string, error) {
	opts = opts.withDefaults()
	// `ip -4 -o addr show` over parsing `hostname -I`: the latter returns every
	// address space-separated, including docker0's, and the bridge address is
	// the wrong answer in the most confusing possible way.
	out, err := p.wsl().Exec(ctx, opts.Distro, "root", "sh", "-c",
		`ip -4 -o addr show eth0 | awk '{print $4}' | cut -d/ -f1`)
	if err != nil {
		return "", fmt.Errorf("reading the engine distro address: %w", err)
	}
	addr := strings.TrimSpace(out)
	if addr == "" {
		return "", errors.New("the engine distro reported no IPv4 address on eth0")
	}
	return addr, nil
}

// rootfsCacheDir is the directory the rootfs download is cached in.
func (o Options) rootfsCacheDir() string {
	base := o.CacheDir
	if base == "" {
		base = o.StateDir
	}
	return filepath.Join(base, "rootfs")
}

// VHDXName is the disk file `wsl --import` creates in the data dir.
const VHDXName = "ext4.vhdx"

// removeDataDir removes the VHDX in dir and then dir itself, but only if
// that left it empty. Anything else in it is the user's, or at least not
// provably Skrog's, and stays. `wsl --unregister` normally deletes the VHDX
// already; this catches a half-finished install.
func removeDataDir(dir string) error {
	if dir == "" {
		return nil
	}
	if err := os.Remove(filepath.Join(dir, VHDXName)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("removing %s: %w", filepath.Join(dir, VHDXName), err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("reading %s: %w", dir, err)
	}
	if len(entries) > 0 {
		return nil
	}
	if err := os.Remove(dir); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("removing %s: %w", dir, err)
	}
	return nil
}

// VerifyRootfsSignature checks a downloaded rootfs's cosign signature the way
// an install with install.verify-signature does, for callers that fetch a
// rootfs themselves: `skrog engine upgrade` and rollback.
func (p *Provisioner) VerifyRootfsSignature(ctx context.Context, opts Options, url, tarball string) error {
	opts = opts.withDefaults()
	opts.RootfsURL = url
	return p.verifyRootfsSignature(ctx, opts, tarball)
}
