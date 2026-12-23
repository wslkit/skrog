//go:build e2e

// Package e2e is the v0.1 acceptance suite (#11).
//
// It drives the real skrog.exe against the real published rootfs on a real
// Windows machine with WSL2 — the class of testing that found all ten of the
// defects the unit tests could not (see #38 for the tally). It deliberately
// shells out to the same binaries a user runs rather than importing internal
// packages: the product is the CLI contract, so that is what gets tested.
//
// Run on any Windows machine with WSL2 and a docker CLI:
//
//	cd test/e2e && go test -tags e2e -timeout 30m -v .
//
// The suite installs into an isolated distro and state dir, and removes both;
// a failure can leave the distro behind, in which case
// `skrog uninstall --state-dir <printed dir> --yes` cleans up.
package e2e

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	distro   = "skrog-e2e-suite"
	pipeName = `\\.\pipe\skrog-e2e-suite`
	// dockerHost matches pipeName in the form the docker CLI wants.
	dockerHost = "npipe:////./pipe/skrog-e2e-suite"
	// dockerPipePath is the same pipe as a path, for `docker run -v`.
	dockerPipePath = "//./pipe/skrog-e2e-suite"
)

// state carries everything the ordered stages share.
type state struct {
	workDir  string // parent-scoped scratch: subtest TempDirs die with the subtest
	skrog    string // built skrog.exe
	docker   string // resolved docker CLI
	stateDir string
	dataDir  string
	proxy    *exec.Cmd
	proxyLog *os.File

	// baselines captured before anything runs, compared after teardown.
	wslProcsBefore int
	ddWorkedBefore bool
	// skrogCtxBefore is the machine's own `skrog` docker context endpoint,
	// empty when it has none. The suite installs beside a real install and
	// shares that one global context with it (#217).
	skrogCtxBefore string
	// distrosBefore is every WSL distro registered before the suite ran. All
	// of them must still be there afterwards: the suite's cleanup once
	// unregistered the developer's real skrog-engine (#610).
	distrosBefore []string
	// uninstalled is set once the Uninstall stage has removed the suite's
	// install, so the cleanup does not uninstall a second time.
	uninstalled bool
}

// TestAcceptance is one ordered scenario, not independent tests: install must
// precede use, use must precede uninstall, and the teardown assertions are
// meaningless unless the earlier stages actually ran. Sub-tests give per-stage
// reporting while a stage failure stops the sequence.
func TestAcceptance(t *testing.T) {
	if os.Getenv("OS") != "Windows_NT" {
		t.Skip("acceptance runs on Windows with WSL2")
	}
	s := &state{workDir: t.TempDir()}
	// A previous run's kept logs would read as this run's.
	os.RemoveAll(keptLogsDir)

	// Resolved up front so a missing CLI skips the suite rather than failing a
	// later stage: a skip inside a sub-stage does not stop the sequence.
	s.docker = findDocker()
	if s.docker == "" {
		t.Skip("no docker CLI found on PATH or in the usual install locations")
	}

	// part says which run a stage belongs to when SKROG_E2E_PART splits the
	// suite; see selectStages.
	stages := []struct {
		name string
		fn   func(t *testing.T, s *state)
		part stagePart
	}{
		{"Baselines", stageBaselines, partBoth},
		{"BuildSkrog", stageBuild, partBoth},
		{"InstallFromPublishedRelease", stageInstall, partBoth},
		{"EnableAuditLog", stageEnableAudit, partMain},
		{"EnableHostCAImport", stageEnableHostCAs, partMain},
		{"StartProxy", stageProxy, partBoth},
		{"StatusNamesTheServedEndpoint", stageStatusEndpoint, partMain},
		{"DoctorReportsHealthy", stageDoctor, partMain},
		{"DoctorBundleCollectsAndRedacts", stageDoctorBundle, partMain},
		{"RunnerCheckReports", stageRunnerCheck, partMain},
		{"DeclarativeExportAndConverge", stageDeclarative, partMain},
		{"EngineLockReflectsInstall", stageLock, partMain},
		{"AirGapBundlePacksRootfs", stageAirGap, partMain},
		{"HelloWorld", stageHelloWorld, partMain},
		{"PrewarmPullsPinnedImages", stagePrewarm, partMain},
		{"AuditLogRecordsCalls", stageAudit, partMain},
		{"AuditTogglesWithoutARestart", stageAuditToggle, partMain},
		{"HostCAsImportedIntoEngine", stageHostCAs, partMain},
		{"BindMountReadThroughContainer", stageBindMount, partMain},
		{"PublishedPortReachableFromWindows", stagePublishedPort, partMain},
		{"PublishScopeLANRelaysAndDoctorNamesHolders", stagePublishScopeLAN, partMain},
		{"EnginePipeMountsAsDockerSocket", stageSocketMount, partMain},
		{"TestcontainersAgainstTheEngine", stageTestcontainers, partMain},
		{"ActRunsAWorkflowLocally", stageAct, partMain},
		{"GitLabPipelineRunsLocally", stageGitLabCILocal, partMain},
		{"DaggerPipelineRuns", stageDagger, partMain},
		{"BuildCacheExportsAndImports", stageBuildCache, partMain},
		{"KindClusterServesFromWindows", stageKind, partMain},
		{"ExecInRunningContainer", stageExec, partMain},
		{"StdinPipeIntoContainer", stageStdinPipe, partMain},
		{"LogsFollowStreams", stageLogsFollow, partMain},
		{"ComposeStack", stageCompose, partMain},
		{"DevContainerUpThroughPipe", stageDevContainer, partMain},
		{"DockerCLIBundleInstalls", stageDockerCLIBundle, partMain},
		{"GPUPassthroughIfPresent", stageGPU, partMain},
		{"PruneReclaimsAndReports", stagePrune, partMain},
		{"WSLIntegrateSharesEngine", stageWSLIntegrate, partMain},
		{"MigrateFromDesktop", stageMigrate, partMain},
		{"EngineConfigValidatesAndApplies", stageEngineConfig, partMain},
		{"NetworkProfilesSwitchEngineConfig", stageProfiles, partMain},
		{"LifecycleHooksFire", stageHooks, partMain},
		{"IdleStopAndOnDemandWake", stageIdle, partMain},
		{"InterruptedClientDoesNotWedgeBridge", stageInterrupt, partMain},
		{"SupervisorRestartReplacesTheProcess", stageSupervisorRestart, partMain},
		{"VsockPathServedEverything", stageVsockServed, partMain},
		{"RemoteEngineOverMutualTLS", stageServeMTLS, partMain},
		{"EngineSnapshotSaveAndList", stageSnapshot, partMain},
		{"UpgradeReportsCurrentAfterInstall", stageUpgradeCheck, partMain},
		{"UpgradeApplyRestartsTheSupervisor", stageUpgradeApply, partMain},
		{"PerWorkspaceEngineIsIsolated", stageTargets, partMain},
		// Late on purpose: it runs `wsl --shutdown`, which takes every distro
		// on the machine down, so everything that wants a warm one has gone
		// first (#465).
		{"EmulationSurvivesAShutdown", stageEmulation, partShutdown},
		// Runs `wsl --shutdown` as well (#702).
		{"DistroFilesSurviveAShutdown", stageDistroFilesShutdown, partShutdown},
		// Also runs `wsl --shutdown`, twice, and edits ~/.wslconfig (#641).
		{"VirtiofsOwnershipRecorded", stageVirtiofsOwnership, partShutdown},
		{"Uninstall", stageUninstall, partBoth},
		{"NothingLeftBehind", stageClean, partBoth},
		{"DockerDesktopStillWorks", stageDesktopIntact, partMain},
	}
	part := os.Getenv("SKROG_E2E_PART")
	if !validPart(part) {
		t.Fatalf("SKROG_E2E_PART=%q: want main, shutdown, or unset for the whole suite", part)
	}

	// Teardown runs even on failure, so a broken run does not strand a distro.
	// The check after it covers the teardown itself, which is what took a
	// real engine in #610.
	t.Cleanup(func() {
		forceCleanup(s)
		checkDistrosIntact(t, s)
	})

	for _, st := range stages {
		if !st.part.runsIn(part) {
			continue
		}
		if !t.Run(st.name, func(t *testing.T) { st.fn(t, s) }) {
			t.Fatalf("stage %s failed; skipping the rest", st.name)
		}
	}
}

// stagePart splits the suite in two on CI (SKROG_E2E_PART), so the stages that
// run `wsl --shutdown` get a runner of their own.
//
// The reason is a hosted-runner fault, not a Skrog one: `wsl --shutdown`
// sometimes never returns there, and every wsl.exe call after it hangs too.
// In one sequence that cost every stage after the shutdown -- Uninstall and
// NothingLeftBehind among them, the checks that uninstalling leaves nothing
// behind -- several times a day. Split, a wedge costs only the shutdown
// run, and the main run still uninstalls and checks for leftovers.
//
// Unset runs everything in one sequence, as before, which is what a local
// run wants.
type stagePart int

const (
	partMain     stagePart = iota // the main run only (the default)
	partShutdown                  // the shutdown run only
	partBoth                      // setup and teardown, in both
)

func validPart(p string) bool { return p == "" || p == "main" || p == "shutdown" }

func (sp stagePart) runsIn(part string) bool {
	switch part {
	case "main":
		return sp != partShutdown
	case "shutdown":
		return sp != partMain
	}
	return true
}

// run executes a command and returns trimmed combined output.
func run(t *testing.T, timeout time.Duration, name string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(name, args...)
	// wsl.exe writes its own messages as UTF-16LE -- distro lists, --version,
	// the "no installed distributions" notice -- so a raw CombinedOutput of
	// them lands in the test log with a NUL between every character:
	//
	//   W^@i^@n^@d^@o^@w^@s^@ ^@S^@u^@b^@s^@y^@s^@t^@e^@m^@...
	//
	// The suite calls wsl.exe directly in several places, and a failure
	// message nobody can read is a failure nobody can act on.
	//
	// WSL_UTF8=1 makes it emit UTF-8 (WSL 0.64.0+). Set for every command
	// rather than only the wsl ones: it is inert everywhere else, and a list
	// of "which commands are really wsl underneath" is the kind of thing that
	// goes stale silently.
	//
	// The product itself does not need this -- internal/wsl/decode.go detects
	// and converts UTF-16 already. This is for the test harness, which
	// bypasses that package by design: it drives the real binaries the way a
	// user does.
	cmd.Env = append(os.Environ(), "WSL_UTF8=1")
	return runBounded(cmd, timeout, name)
}

// runEnv is run() with an explicit environment, for subprocesses that shell
// out to docker and thus need docker's credential helper on PATH (hostEnv adds
// docker's own directory). A real `skrog migrate` inherits a shell where
// Docker Desktop is on PATH; the suite must reproduce that for its subprocess.
func runEnv(t *testing.T, env []string, timeout time.Duration, name string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Env = env
	return runBounded(cmd, timeout, name)
}

// errTimedOut marks a runBounded timeout, for callers that add a hint to it.
var errTimedOut = errors.New("timed out")

// killGrace is how long runBounded still waits for output after killing a
// timed-out command's process tree.
const killGrace = 5 * time.Second

// runBounded runs cmd and returns its trimmed combined output, giving up after
// timeout with "<what> timed out after <timeout>". Every command the suite
// runs with a timeout goes through here.
//
// On timeout it kills the whole process tree, not only cmd's own process.
// Killing only the direct child is not enough (#554): a grandchild that
// inherited the output pipe keeps it open, and the wait for output then lasts
// until that grandchild exits on its own -- a 2s timeout took 29s. A process
// whose parent has already exited is outside the tree taskkill walks, so if
// the pipe is still held killGrace after the kill, it stops waiting and
// returns without the output.
func runBounded(cmd *exec.Cmd, timeout time.Duration, what string) (string, error) {
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Start(); err != nil {
		return "", err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return strings.TrimSpace(buf.String()), err
	case <-time.After(timeout):
	}
	// taskkill /T needs the process alive to find its descendants, so it goes
	// first; Kill covers taskkill itself failing.
	exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid)).Run()
	cmd.Process.Kill()
	select {
	case <-done:
		return strings.TrimSpace(buf.String()), fmt.Errorf("%s %w after %s", what, errTimedOut, timeout)
	case <-time.After(killGrace):
		// Wait is still copying into buf, so it cannot be read here.
		return "", fmt.Errorf("%s %w after %s; output lost: something outside its process tree still held the pipe %s after the kill",
			what, errTimedOut, timeout, killGrace)
	}
}

func must(t *testing.T, out string, err error, what string) string {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v\n%s", what, err, out)
	}
	return out
}

// dockerE runs docker against the suite's engine, never the user's default.
func dockerE(t *testing.T, s *state, timeout time.Duration, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(s.docker, args...)
	cmd.Env = s.dockerEnv()
	return runBounded(cmd, timeout, "docker "+strings.Join(args, " "))
}

func wslProcCount(t *testing.T) int {
	t.Helper()
	out, _ := run(t, 30*time.Second, "tasklist", "/FI", "IMAGENAME eq wsl.exe", "/FO", "CSV", "/NH")
	if strings.Contains(out, "No tasks") {
		return 0
	}
	return len(strings.Split(out, "\n"))
}

// wslDistros lists the registered distro names. wsl.exe writes UTF-16LE; the
// NULs are dropped as elsewhere in the suite.
func wslDistros(t *testing.T) []string {
	t.Helper()
	out, err := run(t, 30*time.Second, "wsl.exe", "--list", "--quiet")
	if err != nil {
		// No distros at all makes wsl.exe exit non-zero on some builds.
		return nil
	}
	var names []string
	for _, l := range strings.Split(strings.ReplaceAll(out, "\x00", ""), "\n") {
		if n := strings.TrimSpace(l); n != "" {
			names = append(names, n)
		}
	}
	return names
}

// checkDistrosIntact fails the run if a distro that was registered before the
// suite is gone after it. The suite only ever owns skrog-e2e-suite and its
// named engine; anything else disappearing is the suite destroying someone's
// data (#610), and has to be loud.
func checkDistrosIntact(t *testing.T, s *state) {
	t.Helper()
	if s.distrosBefore == nil {
		return
	}
	after := map[string]bool{}
	for _, n := range wslDistros(t) {
		after[strings.ToLower(n)] = true
	}
	for _, n := range s.distrosBefore {
		if !after[strings.ToLower(n)] {
			t.Errorf("the distro %q was registered before the suite and is gone after it", n)
		}
	}
}

func stageBaselines(t *testing.T, s *state) {
	if out, err := run(t, 30*time.Second, s.docker, "--version"); err != nil {
		t.Skipf("no docker CLI on PATH (%v: %s); the suite drives the engine through it", err, out)
	}
	s.wslProcsBefore = wslProcCount(t)
	t.Logf("wsl.exe baseline: %d", s.wslProcsBefore)
	s.distrosBefore = wslDistros(t)
	t.Logf("distros before the suite: %v", s.distrosBefore)

	// The `skrog` docker context is a single global object, and this suite
	// installs beside whatever is already on the machine. Recording where it
	// points is how the teardown can prove the suite handed it back (#217) —
	// before that fix, running the acceptance suite silently left the
	// developer's own `docker --context skrog` broken.
	s.skrogCtxBefore = skrogContextEndpoint(t, s)
	if s.skrogCtxBefore == "" {
		t.Log("no `skrog` docker context on this machine before the suite")
	} else {
		t.Logf("`skrog` docker context before: %s", s.skrogCtxBefore)
	}

	// Whether Docker Desktop worked BEFORE decides whether the intact-after
	// stage can claim anything. Recorded, not required.
	if out, err := s.runDocker(t, 60*time.Second, "--context", "desktop-linux", "version", "--format", "{{.Server.Version}}"); err == nil && out != "" {
		s.ddWorkedBefore = true
		t.Logf("Docker Desktop serving version %s", out)
	} else {
		t.Log("Docker Desktop not responding before the suite; the intact-check will be skipped")
	}
}

func stageBuild(t *testing.T, s *state) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	s.skrog = filepath.Join(s.workDir, "skrog.exe")
	cmd := exec.Command("go", "build", "-o", s.skrog, "./cmd/skrog")
	cmd.Dir = repoRoot
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building skrog.exe: %v\n%s", err, out)
	}
	// skrog-relay beside it, as in a release: `wsl-integrate` needs it.
	relay := exec.Command("go", "build", "-o", filepath.Join(s.workDir, "skrog-relay"), "./cmd/skrog-relay")
	relay.Dir = repoRoot
	relay.Env = append(os.Environ(), "GOOS=linux", "CGO_ENABLED=0")
	if out, err := relay.CombinedOutput(); err != nil {
		t.Fatalf("building skrog-relay: %v\n%s", err, out)
	}
}

func stageInstall(t *testing.T, s *state) {
	s.stateDir = filepath.Join(s.workDir, "state")
	s.dataDir = filepath.Join(s.workDir, "data")

	// No rootfs flags: this installs what a user installs, verifying the
	// embedded manifest against the published release asset.
	out, err := run(t, 10*time.Minute, s.skrog, "install",
		"--distro", distro, "--state-dir", s.stateDir, "--data-dir", s.dataDir, "--headless")
	must(t, out, err, "skrog install")

	if !strings.Contains(out, "installed and running") {
		t.Errorf("install output does not report success:\n%s", out)
	}
}

func stageProxy(t *testing.T, s *state) {
	logPath := filepath.Join(s.stateDir, "proxy-e2e.log")
	f, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	s.proxyLog = f

	// The bridge is `skrog supervise`, not `skrog proxy`: it is what real
	// installs run (autostart launches it), and it is where the idle/on-demand
	// behavior the IdleStop stage exercises lives. The suite's own pipe and
	// state dir keep a Skrog or Docker Desktop already on the machine
	// undisturbed — the state dir also scopes the supervisor's single-instance
	// mutex, so a real supervisor can coexist with the suite's.
	s.proxy = exec.Command(s.skrog, "supervise",
		"--distro", distro, "--state-dir", s.stateDir,
		"--pipe", pipeName, "--no-context")
	s.proxy.Stdout = f
	s.proxy.Stderr = f
	if err := s.proxy.Start(); err != nil {
		t.Fatalf("starting supervisor: %v", err)
	}

	// Up when the engine answers, not when the process exists.
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		if out, err := dockerE(t, s, 15*time.Second, "version", "--format", "{{.Server.Version}}"); err == nil && out != "" {
			t.Logf("engine answering: server %s", out)
			return
		}
		time.Sleep(2 * time.Second)
	}
	log, _ := os.ReadFile(logPath)
	t.Fatalf("engine never answered through the pipe. Proxy log:\n%s", log)
}

// stageStatusEndpoint asserts that `skrog status` names the pipe the running
// supervisor actually bound (#273).
//
// This stage is the negative control for the whole feature, for free. The suite
// runs the supervisor on `--pipe \\.\pipe\skrog-e2e-suite`, which is a name
// pipeproxy.SelectPipeName can never return on its own: asked fresh it answers
// docker_engine or skrog_engine. So an implementation that recomputed the
// endpoint instead of reading the supervisor's record would report one of those
// two here and fail — which is exactly the bug #273 warned about, since Docker
// Desktop can start or stop after Skrog chose.
func stageStatusEndpoint(t *testing.T, s *state) {
	out, err := run(t, 30*time.Second, s.skrog, "status", "--state-dir", s.stateDir, "--json")
	must(t, out, err, "skrog status --json")

	var st struct {
		Supervisor string `json:"supervisor"`
		Endpoint   *struct {
			Pipe       string `json:"pipe"`
			DockerHost string `json:"dockerHost"`
			Reason     string `json:"reason"`
		} `json:"endpoint"`
	}
	if jerr := json.Unmarshal([]byte(out), &st); jerr != nil {
		t.Fatalf("status --json unparseable: %v\n%s", jerr, out)
	}
	if st.Supervisor != "running" {
		t.Fatalf("supervisor = %q, want running — the stage before this one started it", st.Supervisor)
	}
	if st.Endpoint == nil {
		t.Fatalf("status reports no endpoint while the supervisor is running:\n%s", out)
	}
	if st.Endpoint.Pipe != pipeName {
		t.Errorf("endpoint.pipe = %q, want %q (the pipe the supervisor was told to bind)",
			st.Endpoint.Pipe, pipeName)
	}
	if st.Endpoint.DockerHost != dockerHost {
		t.Errorf("endpoint.dockerHost = %q, want %q", st.Endpoint.DockerHost, dockerHost)
	}
	if st.Endpoint.Reason == "" {
		t.Error("endpoint.reason is empty; it should say why this pipe was chosen")
	}

	// The human output carries it too: the point of #273 is that the answer
	// must be available without --json and without asking docker.
	text, err := run(t, 30*time.Second, s.skrog, "status", "--state-dir", s.stateDir)
	must(t, text, err, "skrog status")
	for _, want := range []string{pipeName, dockerHost} {
		if !strings.Contains(text, want) {
			t.Errorf("`skrog status` does not mention %q:\n%s", want, text)
		}
	}

}

// stageDoctor runs `skrog doctor --json` against the live install and asserts
// the checks that describe a healthy engine all pass. It does not assert the
// overall exit code: host-specific checks (which docker.exe is on PATH, whether
// a credential helper resolves, the machine's default docker context) depend on
// the developer's or CI runner's environment, not on Skrog, so pinning them
// would make the suite flaky. The engine-shaped checks are what doctor owns.
func stageDoctor(t *testing.T, s *state) {
	// doctor exits non-zero when any check fails (e.g. no docker.exe on the CI
	// runner's PATH), but still writes the full JSON report to stdout, so parse
	// the output regardless of the exit error.
	out, _ := run(t, 60*time.Second, s.skrog, "doctor", "--json", "--state-dir", s.stateDir)
	var rep struct {
		Results []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("doctor --json unparseable: %v\n%s", err, out)
	}

	status := map[string]string{}
	for _, r := range rep.Results {
		status[r.Name] = r.Status
	}

	// With the supervisor up and the engine answering, these must be ok.
	for _, name := range []string{"wsl", "engine", "supervisor"} {
		if status[name] != "ok" {
			t.Errorf("doctor check %q = %q, want ok\nfull report:\n%s", name, status[name], out)
		}
	}
	// Disk should never fail on a machine that just installed the engine.
	if status["disk"] == "fail" {
		t.Errorf("doctor disk check failed unexpectedly\nfull report:\n%s", out)
	}
}

// stageEngineConfig exercises the validated daemon.json surface (#68): set a
// real engine key, confirm it lands in daemon.json and the engine bounces back
// healthy, then clear it. The set goes through `dockerd --validate` and a
// supervisor-cooperative restart, so a green run proves that whole chain end to
// end against the live engine.
func stageEngineConfig(t *testing.T, s *state) {
	set := func(key, value string) (string, error) {
		return run(t, 3*time.Minute, s.skrog, "config", "--state-dir", s.stateDir, "set", key, value)
	}
	get := func(key string) string {
		out, err := run(t, 30*time.Second, s.skrog, "config", "--state-dir", s.stateDir, "get", key)
		must(t, out, err, "config get "+key)
		return strings.TrimSpace(out)
	}
	engineUp := func() bool {
		out, err := dockerE(t, s, 30*time.Second, "version", "--format", "{{.Server.Version}}")
		return err == nil && out != ""
	}

	out, err := set("engine.max-concurrent-downloads", "5")
	must(t, out, err, "config set engine.max-concurrent-downloads 5")
	if got := get("engine.max-concurrent-downloads"); got != "5" {
		t.Fatalf("get after set = %q, want 5", got)
	}
	if !engineUp() {
		t.Fatal("engine did not answer after applying engine config")
	}

	// Clearing with an empty value removes the key and bounces the engine again.
	out, err = set("engine.max-concurrent-downloads", "")
	must(t, out, err, "config set engine.max-concurrent-downloads (clear)")
	if got := get("engine.max-concurrent-downloads"); got != "" {
		t.Fatalf("get after clear = %q, want empty", got)
	}
	if !engineUp() {
		t.Fatal("engine did not answer after clearing engine config")
	}
}

// stageHooks proves the lifecycle hooks (#70): configure a post-start and a
// pre-stop script, bounce the engine through the supervisor, and confirm both
// scripts ran. The hooks fire inside the running supervisor process, so a green
// run exercises the real path a user gets, not a unit stub.
func stageHooks(t *testing.T, s *state) {
	postMarker := filepath.Join(s.workDir, "poststart.marker")
	preMarker := filepath.Join(s.workDir, "prestop.marker")
	os.Remove(postMarker)
	os.Remove(preMarker)

	writeScript := func(name, marker string) string {
		p := filepath.Join(s.workDir, name)
		// A .cmd so config-set's existence check and the supervisor's extension
		// dispatch both apply; it just drops a marker file.
		body := "@echo off\r\necho fired> \"" + marker + "\"\r\n"
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	postScript := writeScript("post-start.cmd", postMarker)
	preScript := writeScript("pre-stop.cmd", preMarker)

	setHook := func(key, val string) {
		out, err := run(t, 30*time.Second, s.skrog, "config", "--state-dir", s.stateDir, "set", key, val)
		must(t, out, err, "config set "+key)
	}
	setHook("hook.post-start", postScript)
	setHook("hook.pre-stop", preScript)
	defer setHook("hook.post-start", "")
	defer setHook("hook.pre-stop", "")

	// Bounce through the supervisor so it observes stop (pre-stop) and start
	// (post-start) transitions and fires both hooks.
	out, err := run(t, 3*time.Minute, s.skrog, "restart", "--state-dir", s.stateDir)
	must(t, out, err, "skrog restart")

	waitFile := func(path, which string) {
		deadline := time.Now().Add(60 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(path); err == nil {
				return
			}
			time.Sleep(500 * time.Millisecond)
		}
		log, _ := os.ReadFile(filepath.Join(s.stateDir, "proxy-e2e.log"))
		tail := string(log)
		if len(tail) > 3000 {
			tail = tail[len(tail)-3000:]
		}
		t.Fatalf("%s hook never ran (no marker %s)\nsupervisor log tail:\n%s", which, path, tail)
	}
	waitFile(preMarker, "pre-stop")
	waitFile(postMarker, "post-start")
}

// stageDeclarative proves the infrastructure-as-code loop (#69): export the
// live install as a skrog.yaml, then feed it back to `install --config` and
// confirm it converges idempotently (skips provisioning, engine stays healthy)
// rather than erroring on the already-installed distro.
func stageDeclarative(t *testing.T, s *state) {
	out, err := run(t, 60*time.Second, s.skrog, "config", "--state-dir", s.stateDir, "export")
	must(t, out, err, "config export")
	if !strings.Contains(out, "distro: "+distro) {
		t.Fatalf("exported YAML missing the distro:\n%s", out)
	}
	if !strings.Contains(out, "engine-version:") {
		t.Fatalf("exported YAML missing the engine version:\n%s", out)
	}

	yamlPath := filepath.Join(s.workDir, "skrog.yaml")
	if err := os.WriteFile(yamlPath, []byte(out), 0o644); err != nil {
		t.Fatal(err)
	}

	// Re-apply the exported file: already installed, so this must converge, not
	// reinstall. --no-autostart keeps it from touching the registry.
	out, err = run(t, 3*time.Minute, s.skrog, "install", "--config", yamlPath,
		"--state-dir", s.stateDir, "--no-autostart")
	must(t, out, err, "install --config (idempotent converge)")

	if v, err := dockerE(t, s, 30*time.Second, "version", "--format", "{{.Server.Version}}"); err != nil || v == "" {
		t.Fatalf("engine not healthy after declarative converge: %v (%s)", err, v)
	}
}

// stageLock proves `skrog lock` (#74) emits a lock that pins the same engine
// the machine is actually running: the reproducible-install guarantee is only
// real if the lock reflects reality, so it is cross-checked against
// `skrog version --json`.
func stageLock(t *testing.T, s *state) {
	lockPath := filepath.Join(s.workDir, "skrog.lock")
	out, err := run(t, 60*time.Second, s.skrog, "lock", "-o", lockPath)
	must(t, out, err, "skrog lock")

	b, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	var lk struct {
		EngineVersion string `json:"engineVersion"`
		Rootfs        struct {
			URL    string `json:"url"`
			SHA256 string `json:"sha256"`
		} `json:"rootfs"`
	}
	if err := json.Unmarshal(b, &lk); err != nil {
		t.Fatalf("lock is not valid JSON: %v\n%s", err, b)
	}
	if !strings.Contains(lk.Rootfs.URL, "rootfs") || len(lk.Rootfs.SHA256) != 64 {
		t.Fatalf("lock rootfs looks wrong: %+v", lk.Rootfs)
	}

	vout, err := run(t, 30*time.Second, s.skrog, "version", "--state-dir", s.stateDir, "--json")
	must(t, vout, err, "skrog version --json")
	var v struct {
		Engine struct {
			Version      string `json:"version"`
			RootfsSHA256 string `json:"rootfsSha256"`
		} `json:"engine"`
	}
	if err := json.Unmarshal([]byte(vout), &v); err != nil {
		t.Fatalf("version --json unparseable: %v\n%s", err, vout)
	}
	if lk.EngineVersion != v.Engine.Version {
		t.Errorf("lock engine %q != installed engine %q", lk.EngineVersion, v.Engine.Version)
	}
	if lk.Rootfs.SHA256 != v.Engine.RootfsSHA256 {
		t.Errorf("lock rootfs sha %q != installed rootfs sha %q", lk.Rootfs.SHA256, v.Engine.RootfsSHA256)
	}
}

// stageProfiles proves the headline of network profiles (#73): a profile
// captures engine config, and switching to it actually applies that config to
// the live engine — the thing every other tool makes you hand-toggle. It also
// checks that `skrog status` names the active profile.
func stageProfiles(t *testing.T, s *state) {
	cfg := func(args ...string) (string, error) {
		return run(t, 3*time.Minute, s.skrog, append([]string{"config", "--state-dir", s.stateDir}, args...)...)
	}
	prof := func(args ...string) (string, error) {
		return run(t, 3*time.Minute, s.skrog, append([]string{"profile", "--state-dir", s.stateDir}, args...)...)
	}
	getDL := func() string {
		out, err := cfg("get", "engine.max-concurrent-downloads")
		must(t, out, err, "config get engine.max-concurrent-downloads")
		return strings.TrimSpace(out)
	}

	// Capture a distinctive engine setting into a "vpn" profile.
	out, err := cfg("set", "engine.max-concurrent-downloads", "7")
	must(t, out, err, "set engine.max-concurrent-downloads 7")
	out, err = prof("create", "vpn")
	must(t, out, err, "profile create vpn")

	// Change the live config, then switch back via the profile and confirm the
	// profile's value was actually re-applied to the engine.
	out, err = cfg("set", "engine.max-concurrent-downloads", "3")
	must(t, out, err, "set engine.max-concurrent-downloads 3")
	if got := getDL(); got != "3" {
		t.Fatalf("precondition: expected 3, got %q", got)
	}

	out, err = prof("switch", "vpn")
	must(t, out, err, "profile switch vpn")
	if got := getDL(); got != "7" {
		t.Fatalf("switch did not re-apply the profile's engine config: got %q, want 7", got)
	}

	// status names the active profile.
	sout, err := run(t, 30*time.Second, s.skrog, "status", "--state-dir", s.stateDir, "--json")
	must(t, sout, err, "status --json")
	var st struct {
		Profile string `json:"profile"`
	}
	if err := json.Unmarshal([]byte(sout), &st); err != nil {
		t.Fatalf("status --json unparseable: %v\n%s", err, sout)
	}
	if st.Profile != "vpn" {
		t.Errorf("status profile = %q, want vpn", st.Profile)
	}

	if out, err := prof("list"); err != nil || !strings.Contains(out, "vpn") {
		t.Fatalf("profile list missing vpn: %v\n%s", err, out)
	}

	// Clean up: remove the profile and the setting so later stages start clean.
	prof("delete", "vpn")
	cfg("set", "engine.max-concurrent-downloads", "")
}

// stageAirGap proves `skrog bundle` (#75) packs a self-contained, verified
// archive: the rootfs plus a skrog.lock. It reuses the rootfs already cached in
// the state dir, so it does not re-download. The full offline install path is
// verified separately (it reuses the same checksum-verified local-rootfs import
// a networked install uses); here we assert the bundle a connected machine
// produces is complete and self-describing.
func stageAirGap(t *testing.T, s *state) {
	bundlePath := filepath.Join(s.workDir, "bundle.zip")
	out, err := run(t, 5*time.Minute, s.skrog, "bundle", "-o", bundlePath, "--state-dir", s.stateDir)
	must(t, out, err, "skrog bundle")

	zr, err := zip.OpenReader(bundlePath)
	if err != nil {
		t.Fatalf("bundle is not a valid zip: %v", err)
	}
	defer zr.Close()

	var lockData []byte
	var rootfsSize uint64
	for _, f := range zr.File {
		switch {
		case f.Name == "skrog.lock":
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			lockData = readAll(t, rc)
			rc.Close()
		case strings.HasSuffix(f.Name, ".tar.gz"):
			rootfsSize = f.UncompressedSize64
		}
	}

	if lockData == nil {
		t.Fatal("bundle is missing skrog.lock")
	}
	var lk struct {
		EngineVersion string `json:"engineVersion"`
		Rootfs        struct {
			SHA256 string `json:"sha256"`
		} `json:"rootfs"`
	}
	if err := json.Unmarshal(lockData, &lk); err != nil {
		t.Fatalf("bundle lock is not valid JSON: %v\n%s", err, lockData)
	}
	if lk.EngineVersion == "" || len(lk.Rootfs.SHA256) != 64 {
		t.Fatalf("bundle lock looks wrong: %+v", lk)
	}
	if rootfsSize < 1<<20 {
		t.Fatalf("bundle rootfs is implausibly small (%d bytes)", rootfsSize)
	}
}

func readAll(t *testing.T, r interface{ Read([]byte) (int, error) }) []byte {
	t.Helper()
	var buf []byte
	tmp := make([]byte, 32*1024)
	for {
		n, err := r.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			break
		}
	}
	return buf
}

// stageEnableAudit turns on the audit log before the supervisor starts, so the
// bridge records the container-affecting calls the later stages make. The
// handler is chosen at supervise start, which is why this runs before StartProxy.
func stageEnableAudit(t *testing.T, s *state) {
	out, err := run(t, 30*time.Second, s.skrog, "config", "--state-dir", s.stateDir, "set", "audit", "on")
	must(t, out, err, "config set audit on")
}

// stageAudit verifies the audit log (#121) captured HelloWorld's activity: a
// fresh engine pulls hello-world, then creates and starts a container — each a
// JSON-lines record the bridge wrote.
func stageAudit(t *testing.T, s *state) {
	var out string
	deadline := time.Now().Add(15 * time.Second)
	for {
		o, err := run(t, 30*time.Second, s.skrog, "audit", "--state-dir", s.stateDir, "tail")
		must(t, o, err, "audit tail")
		out = o
		if strings.Contains(out, "container-create") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("audit log never recorded a container-create:\n%s", out)
		}
		time.Sleep(500 * time.Millisecond)
	}

	for _, want := range []string{"image-pull", "container-create", "container-start"} {
		if !strings.Contains(out, want) {
			t.Errorf("audit log missing a %q record:\n%s", want, out)
		}
	}
	// Every line is a well-formed JSON event with an action.
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		var ev struct {
			Action string `json:"action"`
			Time   string `json:"time"`
		}
		if err := json.Unmarshal([]byte(line), &ev); err != nil || ev.Action == "" || ev.Time == "" {
			t.Fatalf("audit line is not a valid event: %q (%v)", line, err)
		}
	}

	// `audit trace` (#152): run a docker command under the trace and check the
	// summary attributes its container to it. hello-world is already pulled, so
	// the expected records are create/start, not a pull. The child inherits the
	// suite's DOCKER_HOST so it reaches the suite's engine.
	out, err := runEnv(t, s.dockerEnv(), 3*time.Minute, s.skrog,
		"audit", "--state-dir", s.stateDir, "--json", "trace", "--", s.docker, "run", "--rm", "hello-world")
	must(t, out, err, "audit trace")
	// The traced command prints to the same stdout; the JSON summary is the
	// trailing object.
	i := strings.LastIndex(out, "\n{")
	if i < 0 {
		t.Fatalf("no JSON summary in trace output:\n%s", out)
	}
	var sum struct {
		ExitCode int            `json:"exitCode"`
		Events   int            `json:"events"`
		Actions  map[string]int `json:"actions"`
	}
	if err := json.Unmarshal([]byte(out[i+1:]), &sum); err != nil {
		t.Fatalf("trace summary is not JSON: %v\n%s", err, out[i+1:])
	}
	if sum.ExitCode != 0 || sum.Events == 0 || sum.Actions["container-create"] < 1 {
		t.Fatalf("trace summary did not attribute the container run: %+v", sum)
	}
	t.Logf("audit trace attributed %d events (%d container-create) to the traced docker run", sum.Events, sum.Actions["container-create"])
}

// stageSnapshot exercises `skrog snapshot` (#122): a real `wsl --export` of the
// engine distro with a recorded checksum, listed and deleted. The full restore
// (unregister + re-import) is destructive and verified separately on a throwaway
// distro; here we prove save/list/delete against the live engine near the end of
// the run, where the export's brief engine bounce disturbs nothing (Uninstall is
// next). Flags come before the subcommand, as the CLI expects.
func stageSnapshot(t *testing.T, s *state) {
	out, err := run(t, 3*time.Minute, s.skrog, "snapshot", "--state-dir", s.stateDir, "--force", "save", "e2e")
	must(t, out, err, "snapshot save")

	out, err = run(t, 30*time.Second, s.skrog, "snapshot", "--state-dir", s.stateDir, "list")
	must(t, out, err, "snapshot list")
	if !strings.Contains(out, "e2e") {
		t.Fatalf("snapshot list missing the saved snapshot:\n%s", out)
	}

	// The archive and its checksum sidecar are on disk.
	if _, err := os.Stat(filepath.Join(s.stateDir, "snapshots", "e2e.tar")); err != nil {
		t.Errorf("snapshot archive not written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.stateDir, "snapshots", "e2e.json")); err != nil {
		t.Errorf("snapshot metadata not written: %v", err)
	}

	// `skrog reset --to` (#142): the runner's clean slate. Resetting to the
	// snapshot just taken is non-destructive in effect and exercises the whole
	// path — verify, unregister, import, engine back — with a real timing that
	// the log records for the fast-restore follow-up.
	out, err = run(t, 5*time.Minute, s.skrog, "reset", "--state-dir", s.stateDir, "--json", "--to", "e2e")
	must(t, out, err, "skrog reset --to e2e")
	// Supervisor log lines may precede the JSON on the combined stream.
	if i := strings.Index(out, "{"); i >= 0 {
		out = out[i:]
	}
	var rs struct {
		Snapshot string `json:"snapshot"`
		Millis   int64  `json:"ms"`
	}
	if err := json.Unmarshal([]byte(out), &rs); err != nil || rs.Snapshot != "e2e" {
		t.Fatalf("reset --json unexpected (%v):\n%s", err, out)
	}
	if v, err := dockerE(t, s, 2*time.Minute, "version", "--format", "{{.Server.Version}}"); err != nil || v == "" {
		t.Fatalf("engine did not answer after reset: %v\n%s", err, v)
	}
	t.Logf("reset to snapshot in %d ms; engine answering", rs.Millis)

	out, err = run(t, 30*time.Second, s.skrog, "snapshot", "--state-dir", s.stateDir, "delete", "e2e")
	must(t, out, err, "snapshot delete")
	out, _ = run(t, 30*time.Second, s.skrog, "snapshot", "--state-dir", s.stateDir, "list")
	if strings.Contains(out, "e2e") {
		t.Errorf("snapshot still listed after delete:\n%s", out)
	}
}

// stageEnableHostCAs turns on host-CA import before the supervisor starts, so
// the engine trusts the host's roots (#62). Set here (like the audit log)
// because the network config is read at supervise start. Harmless to the rest
// of the run: it only adds trusted roots.
func stageEnableHostCAs(t *testing.T, s *state) {
	out, err := run(t, 30*time.Second, s.skrog, "config", "--state-dir", s.stateDir, "set", "network.import-host-cas", "on")
	must(t, out, err, "config set network.import-host-cas on")
}

// stageHostCAs verifies the host CA import landed in the engine's trust store.
func stageHostCAs(t *testing.T, s *state) {
	// One file per imported cert lands under the CA source dir (Alpine splits them).
	out, err := run(t, 60*time.Second, "wsl.exe", "-d", distro, "-u", "root", "sh", "-c",
		"find /usr/local/share/ca-certificates -name 'skrog-host-*.crt' | wc -l")
	if err != nil {
		t.Fatalf("checking imported CAs: %v\n%s", err, out)
	}
	out = strings.TrimSpace(strings.ReplaceAll(out, "\x00", ""))
	if out == "0" || out == "" {
		t.Fatalf("no host CA certificates imported into the engine (got %q)", out)
	}
	t.Logf("engine now trusts %s imported host CA certificate(s)", out)
}

// stageDevContainer proves the Dev Containers CLI works against the Skrog
// engine with no shim (#67): `devcontainer up` builds and starts a container —
// including a Windows-path workspace bind mount the bridge rewrites — and
// `devcontainer exec` runs a command inside it. Skipped when the CLI is not
// installed (it needs Node + @devcontainers/cli), so CI without them is fine.
func stageDevContainer(t *testing.T, s *state) {
	dc, err := exec.LookPath("devcontainer")
	if err != nil {
		t.Skip("devcontainer CLI not on PATH; install @devcontainers/cli to exercise this")
	}
	ws := filepath.Join(s.workDir, "dcws")
	if err := os.MkdirAll(filepath.Join(ws, ".devcontainer"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".devcontainer", "devcontainer.json"),
		[]byte(`{"image":"alpine:3.20","runArgs":["--label","skrog-dc-e2e"]}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// devcontainer shells out to docker; point both at the suite's engine.
	env := append(os.Environ(),
		"DOCKER_HOST="+dockerHost,
		"PATH="+filepath.Dir(s.docker)+string(os.PathListSeparator)+os.Getenv("PATH"),
	)
	defer func() { // best-effort teardown of the dev container
		ids, _ := dockerE(t, s, 30*time.Second, "ps", "-aq", "--filter", "label=skrog-dc-e2e")
		for _, id := range strings.Fields(ids) {
			dockerE(t, s, 30*time.Second, "rm", "-f", id)
		}
	}()

	out, err := runEnv(t, env, 5*time.Minute, dc, "up", "--workspace-folder", ws)
	must(t, out, err, "devcontainer up")
	if !strings.Contains(out, `"outcome":"success"`) {
		t.Fatalf("devcontainer up did not succeed:\n%s", out)
	}

	out, err = runEnv(t, env, 2*time.Minute, dc, "exec", "--workspace-folder", ws,
		"sh", "-c", "echo dc-exec-ok && cat /etc/alpine-release")
	must(t, out, err, "devcontainer exec")
	if !strings.Contains(out, "dc-exec-ok") {
		t.Fatalf("devcontainer exec output unexpected:\n%s", out)
	}
	t.Logf("Dev Containers CLI ran through the Skrog pipe")
}

// stageServeMTLS proves the remote-engine door (#123): mint the mutual-TLS
// material, run `skrog serve --tcp` on loopback, and reach the engine with a
// stock docker client over TCP+TLS — then confirm a client WITHOUT the signed
// certificate is refused, which is the whole guarantee.
func stageServeMTLS(t *testing.T, s *state) {
	// A port the system hands out now, not a fixed one: 52376 sat in Windows'
	// ephemeral range, where any outgoing connection could be holding it, and a
	// serve that cannot bind exits (run 49225441345).
	addr := freeLoopbackAddr(t)

	out, err := run(t, 60*time.Second, s.skrog, "serve", "cert",
		"--state-dir", s.stateDir, "--host", "127.0.0.1")
	must(t, out, err, "skrog serve cert")

	tlsDir := filepath.Join(s.stateDir, "tls")
	ca := filepath.Join(tlsDir, "ca.pem")
	cert := filepath.Join(tlsDir, "client.pem")
	key := filepath.Join(tlsDir, "client-key.pem")
	for _, f := range []string{ca, cert, key, filepath.Join(tlsDir, "server.pem")} {
		if _, err := os.Stat(f); err != nil {
			t.Fatalf("expected TLS material %s: %v", f, err)
		}
	}

	// Run the server in the background; it serves until killed.
	// Its output is kept, and its exit watched, so a serve that dies says why
	// instead of leaving 30 seconds of "connection refused".
	srv := exec.Command(s.skrog, "serve", "--state-dir", s.stateDir, "--tcp", addr)
	srvOut := &syncBuffer{}
	srv.Stdout, srv.Stderr = srvOut, srvOut
	if err := srv.Start(); err != nil {
		t.Fatalf("starting skrog serve: %v", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- srv.Wait() }()
	defer func() {
		srv.Process.Kill()
		<-exited
	}()

	// Poll the TLS endpoint until the listener is up (or give up).
	host := "tcp://" + addr
	var verOut string
	deadline := time.Now().Add(30 * time.Second)
	for {
		verOut, err = run(t, 30*time.Second, s.docker, "-H", host,
			"--tlsverify", "--tlscacert", ca, "--tlscert", cert, "--tlskey", key,
			"version", "--format", "{{.Server.Version}}")
		if err == nil {
			break
		}
		select {
		case werr := <-exited:
			exited <- werr // the deferred cleanup waits on it too
			t.Fatalf("skrog serve --tcp %s exited before the engine answered (%v); its output:\n%s",
				addr, werr, srvOut)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("docker over mutual TLS never succeeded: %v\n%s\nskrog serve output:\n%s",
				err, verOut, srvOut)
		}
		time.Sleep(time.Second)
	}
	if verOut == "" {
		t.Fatalf("engine reported no version over TLS:\n%s", verOut)
	}
	t.Logf("reached the engine over mutual TLS; server version %s", verOut)

	// The mutual half: a client that presents no certificate must be refused.
	out, err = run(t, 20*time.Second, s.docker, "-H", host,
		"--tlsverify", "--tlscacert", ca,
		"version", "--format", "{{.Server.Version}}")
	if err == nil {
		t.Fatalf("engine answered a client with NO certificate — mutual TLS is not enforced:\n%s", out)
	}
	t.Logf("client without a signed certificate correctly refused")

	// The client side (#138): register the loopback server as a remote, prove
	// the round trip through the docker context it creates, and clean up.
	// `remote use` is deliberately not exercised: it would switch the machine's
	// current docker context, which the suite must leave alone.
	if _, err := exec.LookPath("docker"); err != nil {
		t.Log("no docker on PATH for the remote client round trip; skipping that part")
		return
	}
	out, err = run(t, 60*time.Second, s.skrog, "remote", "--state-dir", s.stateDir,
		"--host", host, "--certs", tlsDir, "add", "e2e-loop")
	must(t, out, err, "skrog remote add")
	defer run(t, 30*time.Second, s.skrog, "remote", "--state-dir", s.stateDir, "remove", "e2e-loop")

	out, err = run(t, 30*time.Second, s.skrog, "remote", "--state-dir", s.stateDir, "--json", "list")
	must(t, out, err, "skrog remote list --json")
	if !strings.Contains(out, `"e2e-loop"`) {
		t.Fatalf("remote list --json does not show the remote:\n%s", out)
	}

	out, err = run(t, 60*time.Second, s.skrog, "remote", "--state-dir", s.stateDir, "test", "e2e-loop")
	must(t, out, err, "skrog remote test")
	if !strings.Contains(out, verOut) {
		t.Errorf("remote test did not report server version %q:\n%s", verOut, out)
	}
	t.Logf("remote client round trip through context skrog-e2e-loop OK")
}

// freeLoopbackAddr asks the system for a loopback port nothing holds, then
// releases it for the caller. Another process could take it in between, but
// that window is milliseconds, where a fixed port in the ephemeral range can
// be held for the whole run.
func freeLoopbackAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("finding a free loopback port: %v", err)
	}
	addr := l.Addr().String()
	l.Close()
	return addr
}

// syncBuffer is a bytes.Buffer a child process can write to while the test
// reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// stageDockerCLIBundle proves `skrog cli install` (#66) fetches and installs
// the pinned upstream docker CLI + compose + buildx, checksum-verified, and that
// each one runs. It keeps the embedded pins honest: a rotted URL or a drifted
// checksum fails here. PATH is left alone (--no-path) and the plugins land in a
// throwaway DOCKER_CONFIG so the machine's real environment is untouched.
func stageDockerCLIBundle(t *testing.T, s *state) {
	cfg := filepath.Join(s.workDir, "clibundle-dockercfg")
	env := append(os.Environ(), "DOCKER_CONFIG="+cfg)

	out, err := runEnv(t, env, 5*time.Minute, s.skrog, "cli", "install",
		"--no-path", "--state-dir", s.stateDir)
	must(t, out, err, "skrog cli install")

	docker := filepath.Join(s.stateDir, "bin", "docker.exe")
	if _, err := os.Stat(docker); err != nil {
		t.Fatalf("bundled docker.exe not installed: %v", err)
	}

	// Each tool must run. These are client-only (no engine needed), so they
	// pass regardless of engine state.
	for _, tc := range []struct {
		what string
		args []string
		want string
	}{
		{"docker --version", []string{"--version"}, "Docker version"},
		{"docker compose version", []string{"compose", "version"}, "Docker Compose"},
		{"docker buildx version", []string{"buildx", "version"}, "buildx"},
	} {
		out, err := runEnv(t, env, time.Minute, docker, tc.args...)
		must(t, out, err, tc.what)
		if !strings.Contains(out, tc.want) {
			t.Errorf("%s output %q does not contain %q", tc.what, out, tc.want)
		}
	}
	// The credential helper is placed on the bin dir (no `list` here — that would
	// read the machine's real stored credentials).
	if _, err := os.Stat(filepath.Join(s.stateDir, "bin", "docker-credential-wincred.exe")); err != nil {
		t.Errorf("credential helper not installed: %v", err)
	}
	t.Logf("docker CLI bundle installed and every tool runs")
}

// stageGPU proves NVIDIA GPU passthrough (#83) end to end when the machine has
// an NVIDIA GPU, and skips cleanly when it does not (CI, AMD/Intel). It enables
// GPU, checks the CDI device registered, and runs nvidia-smi in a container via
// `--device nvidia.com/gpu=all` — the whole point of the feature.
func stageGPU(t *testing.T, s *state) {
	out, err := run(t, 60*time.Second, "wsl.exe", "-d", distro, "-u", "root", "sh", "-c",
		"[ -e /dev/dxg ] && [ -e /usr/lib/wsl/lib/libcuda.so.1 ] && echo gpu-ok")
	if err != nil || !strings.Contains(out, "gpu-ok") {
		t.Skip("no NVIDIA GPU visible to WSL; skipping GPU passthrough")
	}

	out, err = run(t, 60*time.Second, s.skrog, "enable-gpu", "--state-dir", s.stateDir, "--distro", distro)
	must(t, out, err, "skrog enable-gpu")
	defer run(t, 30*time.Second, s.skrog, "enable-gpu", "--off", "--state-dir", s.stateDir, "--distro", distro)

	// The CDI device must be registered with the engine.
	info, err := dockerE(t, s, 30*time.Second, "info")
	must(t, info, err, "docker info")
	if !strings.Contains(info, "nvidia.com/gpu") {
		t.Fatalf("engine did not register the nvidia CDI device:\n%s", info)
	}

	// A container must see the GPU through the hookless CDI spec. ubuntu (glibc)
	// runs the WSL-injected nvidia-smi.
	out, err = dockerE(t, s, 5*time.Minute, "run", "--rm", "--device", "nvidia.com/gpu=all",
		"ubuntu:22.04", "nvidia-smi", "-L")
	must(t, out, err, "docker run --device nvidia.com/gpu=all nvidia-smi")
	if !strings.Contains(out, "GPU 0") {
		t.Fatalf("nvidia-smi listed no GPU in the container:\n%s", out)
	}
	t.Logf("GPU reachable in a container: %s", strings.TrimSpace(out))

	// `--gpus all` (#139) needs nvidia-cdi-hook present when dockerd started;
	// rootfs 29.7.2-4+ ships it. Assert it only where the rootfs has it, so the
	// suite stays honest on an older published rootfs.
	hook, _ := run(t, 30*time.Second, "wsl.exe", "-d", distro, "-u", "root", "sh", "-c",
		"command -v nvidia-cdi-hook >/dev/null 2>&1 && echo hook-present")
	if !strings.Contains(hook, "hook-present") {
		t.Log("rootfs has no nvidia-cdi-hook; --gpus all not asserted (use --device nvidia.com/gpu=all)")
		return
	}
	out, err = dockerE(t, s, 3*time.Minute, "run", "--rm", "--gpus", "all", "ubuntu:22.04", "nvidia-smi", "-L")
	must(t, out, err, "docker run --gpus all nvidia-smi")
	if !strings.Contains(out, "GPU 0") {
		t.Fatalf("--gpus all did not reach the GPU:\n%s", out)
	}
	t.Logf("--gpus all routed to the CDI spec: %s", strings.TrimSpace(out))
}

// stagePrewarm proves `skrog prewarm` (#149) pulls a pinned list through
// whatever docker targets — here the suite's engine via DOCKER_HOST — and
// reports per-image results. hello-world is already present; alpine:latest is
// new, and pre-pulling it here is exactly the warm-up the later stages enjoy.
func stagePrewarm(t *testing.T, s *state) {
	list := filepath.Join(s.workDir, "images.txt")
	if err := os.WriteFile(list, []byte("# pinned by the suite\nhello-world\nalpine:latest\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runEnv(t, s.dockerEnv(), 5*time.Minute, s.skrog, "prewarm", "--json", list)
	must(t, out, err, "skrog prewarm")
	var res struct {
		Pulled int `json:"pulled"`
		Failed int `json:"failed"`
		Images []struct {
			Ref string `json:"ref"`
			OK  bool   `json:"ok"`
		} `json:"images"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("prewarm --json is not JSON: %v\n%s", err, out)
	}
	if res.Pulled != 2 || res.Failed != 0 || len(res.Images) != 2 {
		t.Fatalf("prewarm result unexpected: %+v", res)
	}
	t.Logf("prewarm pulled %d pinned images through the suite's engine", res.Pulled)
}

// stageDoctorBundle runs `skrog doctor --bundle` against the live install
// (#658): every item is collected from a real engine, and the runner's user
// name, which is in the state directory's path, appears nowhere in the zip.
func stageDoctorBundle(t *testing.T, s *state) {
	out := filepath.Join(s.workDir, "diag.zip")
	o, err := run(t, 5*time.Minute, s.skrog, "doctor", "--bundle", "--state-dir", s.stateDir, out)
	must(t, o, err, "skrog doctor --bundle")

	zr, err := zip.OpenReader(out)
	if err != nil {
		t.Fatalf("opening the bundle: %v", err)
	}
	defer zr.Close()
	files := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		files[f.Name] = string(b)
	}

	for _, name := range []string{"manifest.txt", "doctor.json", "doctor.md", "version.json",
		"status.json", "config.txt", "policy.txt", "logs/supervisor.log", "logs/dockerd.log"} {
		if strings.TrimSpace(files[name]) == "" {
			t.Errorf("bundle has no %s\nmanifest:\n%s", name, files["manifest.txt"])
		}
	}
	if m := files["manifest.txt"]; strings.Contains(m, "Could not be collected") {
		t.Logf("the bundle could not collect everything:\n%s", m)
	}
	if user := os.Getenv("USERNAME"); len(user) >= 3 {
		for name, body := range files {
			if strings.Contains(strings.ToLower(body), strings.ToLower(user)) {
				t.Errorf("%s holds the user name %q", name, user)
			}
		}
	}
	t.Logf("bundle: %d files", len(files))
}

// stageRunnerCheck proves `skrog runner check` (#150) evaluates the machine
// and reports findings in the documented shape, with the exit code agreeing
// with the verdict. The suite machine is normally not a runner (no auto-logon,
// and the suite installs with --no-autostart), so the expected verdict is "not
// ready" — but the assertions hold either way, so a real runner passes too.
func stageRunnerCheck(t *testing.T, s *state) {
	out, err := run(t, 60*time.Second, s.skrog, "runner", "--state-dir", s.stateDir, "--json", "check")
	// A non-zero exit is the expected verdict here, not a failure of the command.
	var res struct {
		Ready    bool `json:"ready"`
		Findings []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"findings"`
	}
	if jerr := json.Unmarshal([]byte(out), &res); jerr != nil {
		t.Fatalf("runner check --json is not JSON (%v): %v\n%s", jerr, err, out)
	}
	names := map[string]bool{}
	for _, f := range res.Findings {
		names[f.Name] = true
		if f.Status != "ok" && f.Status != "warn" && f.Status != "fail" {
			t.Errorf("finding %s has status %q", f.Name, f.Status)
		}
	}
	for _, want := range []string{"autologon", "autostart", "supervisor", "engine"} {
		if !names[want] {
			t.Errorf("runner check is missing the %q finding: %+v", want, res.Findings)
		}
	}
	if res.Ready != (err == nil) {
		t.Errorf("exit code disagrees with the verdict: ready=%v err=%v", res.Ready, err)
	}
	t.Logf("runner check: ready=%v, %d findings", res.Ready, len(res.Findings))
}

// stagePrune proves `skrog prune` (#145) runs against the suite's engine and
// reports per-step results. Earlier stages leave stopped containers and
// dangling layers behind, so there is usually something to reclaim — but the
// assertion is on shape and success, not a byte count. Tagged images survive
// (no --all), so later stages keep hello-world and alpine.
func stagePrune(t *testing.T, s *state) {
	out, err := runEnv(t, s.dockerEnv(), 3*time.Minute, s.skrog, "prune", "--json", "--build-cache")
	must(t, out, err, "skrog prune")
	var res struct {
		ReclaimedBytes int64 `json:"reclaimedBytes"`
		Failed         int   `json:"failed"`
		Steps          []struct {
			Name  string `json:"name"`
			Error string `json:"error"`
		} `json:"steps"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("prune --json is not JSON: %v\n%s", err, out)
	}
	if res.Failed != 0 || len(res.Steps) != 3 {
		t.Fatalf("prune result unexpected: %+v", res)
	}
	t.Logf("prune reclaimed %d bytes over %d steps", res.ReclaimedBytes, len(res.Steps))
}

func stageHelloWorld(t *testing.T, s *state) {
	out, err := dockerE(t, s, 5*time.Minute, "run", "--rm", "hello-world")
	must(t, out, err, "docker run hello-world")
	if !strings.Contains(out, "Hello from Docker!") {
		t.Errorf("unexpected hello-world output:\n%s", out)
	}
}

func stageBindMount(t *testing.T, s *state) {
	// The #7 chain end to end: a Windows path, rewritten by the proxy,
	// automounted by WSL, read by a container. Every link has failed at least
	// once in isolation; this is the only test that exercises them together.
	dir := t.TempDir()
	const proof = "bind-mount-proof-e2e"
	if err := os.WriteFile(filepath.Join(dir, "proof.txt"), []byte(proof), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := dockerE(t, s, 3*time.Minute, "run", "--rm",
		"-v", dir+":/data:ro", "alpine:latest", "cat", "/data/proof.txt")
	must(t, out, err, "bind mount read")
	if !strings.Contains(out, proof) {
		t.Errorf("container read %q, want %q — path translation or automount broke", out, proof)
	}
}

// stagePublishedPort proves `docker run -p` is reachable from Windows. It is
// the check that would have caught the userland-proxy trap: with docker-proxy
// relaying, a connection from the Windows side arrives in the container with a
// 127.0.0.1 source under mirrored networking and the reply never returns, so
// `curl localhost:<port>` hangs while everything else looks healthy.
func stagePublishedPort(t *testing.T, s *state) {
	const port = "58080"
	if out, err := dockerE(t, s, 3*time.Minute, "run", "-d", "--name", "e2e-port",
		"-p", port+":80", "nginx:alpine"); err != nil {
		t.Fatalf("starting nginx: %v\n%s", err, out)
	}
	defer dockerE(t, s, time.Minute, "rm", "-f", "e2e-port")

	// nginx needs a moment; poll rather than sleep a fixed amount.
	client := &http.Client{Timeout: 5 * time.Second}
	deadline := time.Now().Add(90 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		resp, err := client.Get("http://127.0.0.1:" + port + "/")
		if err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				if !strings.Contains(string(body), "nginx") {
					t.Errorf("published port answered, but not with nginx: %q", body)
				}
				return
			}
			lastErr = fmt.Errorf("status %d", resp.StatusCode)
		} else {
			lastErr = err
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatalf("published port %s never answered from Windows: %v "+
		"(engine.userland-proxy must be false for -p to work under mirrored networking)", port, lastErr)
}

// stagePublishScopeLAN turns on network.publish-scope lan for the suite's
// install and checks both halves of #540's relay item: a published port
// answers on the runner's own non-loopback address through the supervisor's
// relay, and doctor reads the Windows socket table and says so -- then, for a
// port this test process already holds on every interface, doctor names the
// holder instead of calling it relayed.
func stagePublishScopeLAN(t *testing.T, s *state) {
	cfg := func(args ...string) (string, error) {
		return run(t, time.Minute, s.skrog, append([]string{"config", "--state-dir", s.stateDir}, args...)...)
	}
	out, err := cfg("set", "network.publish-scope", "lan")
	must(t, out, err, "config set network.publish-scope lan")
	defer cfg("set", "network.publish-scope", "loopback")

	// A port this process holds on every interface, before any container asks
	// for it: the relay cannot bind it, so doctor must name us.
	held, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("holding a port: %v", err)
	}
	defer held.Close()
	heldPort := held.Addr().(*net.TCPAddr).Port

	const relayed = "58081"
	for _, spec := range []string{relayed + ":80", strconv.Itoa(heldPort) + ":80"} {
		name := "e2e-lan-" + strings.SplitN(spec, ":", 2)[0]
		if out, err := dockerE(t, s, 3*time.Minute, "run", "-d", "--name", name, "-p", spec, "nginx:alpine"); err != nil {
			t.Fatalf("starting nginx on %s: %v\n%s", spec, err, out)
		}
		defer dockerE(t, s, time.Minute, "rm", "-f", name)
	}

	// Reach the relayed port on a non-loopback address of this machine: that
	// address is only served by the relay's wildcard listener.
	var lanIP string
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() && !n.IP.IsLinkLocalUnicast() {
				lanIP = n.IP.String()
				break
			}
		}
	}
	if lanIP == "" {
		t.Fatal("no non-loopback IPv4 address on this runner to test the relay through")
	}
	client := &http.Client{Timeout: 5 * time.Second}
	deadline := time.Now().Add(90 * time.Second)
	var lastErr error
	for {
		resp, err := client.Get("http://" + net.JoinHostPort(lanIP, relayed) + "/")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
			err = fmt.Errorf("status %d", resp.StatusCode)
		}
		lastErr = err
		if time.Now().After(deadline) {
			t.Fatalf("port %s never answered on %s through the relay: %v", relayed, lanIP, lastErr)
		}
		time.Sleep(2 * time.Second)
	}

	// Doctor, from the OS socket table.
	out, _ = run(t, 2*time.Minute, s.skrog, "doctor", "--state-dir", s.stateDir, "--json")
	var rep struct {
		Results []struct {
			Name    string `json:"name"`
			Status  string `json:"status"`
			Summary string `json:"summary"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("doctor --json unparseable: %v\n%s", err, out)
	}
	var got string
	for _, r := range rep.Results {
		if r.Name == "published-ports" {
			got = r.Status + ": " + r.Summary
		}
	}
	t.Logf("doctor published-ports: %s", got)
	self := strings.ToLower(filepath.Base(os.Args[0]))
	if !strings.HasPrefix(got, "warn: ") ||
		!strings.Contains(strings.ToLower(got), fmt.Sprintf("%d held by %s", heldPort, self)) {
		t.Errorf("doctor should warn that %d is held by %s; got %q", heldPort, self, got)
	}
	if strings.Contains(got, relayed) {
		t.Errorf("doctor flagged %s, which the relay does hold: %q", relayed, got)
	}
}

// stageSocketMount proves the engine's own pipe can be mounted as
// /var/run/docker.sock, which is how Testcontainers' Ryuk, docker-in-docker
// helpers and CI images that talk to "the local engine" are wired (#144). The
// proxy maps the Windows pipe to the engine's socket inside the distro; without
// that, the daemon sees a UNC path it cannot bind-mount.
func stageSocketMount(t *testing.T, s *state) {
	out, err := dockerE(t, s, 3*time.Minute, "run", "--rm",
		"-v", dockerPipePath+":/var/run/docker.sock",
		"docker:cli", "version", "--format", "{{.Server.Version}}")
	must(t, out, err, "docker CLI in a container through the mounted engine socket")
	if !strings.Contains(out, "29.") {
		t.Errorf("containerized docker CLI reported server %q, want an engine version", out)
	}
}

// stageTestcontainers runs the Testcontainers acceptance module (a separate Go
// module so its dependency tree stays out of skrog's) against the suite's
// engine (#144). Testcontainers is the single best proxy for "does this engine
// behave like Docker Desktop": it maps a published port and polls it from the
// host, and its Ryuk reaper mounts the engine's own docker socket.
func stageTestcontainers(t *testing.T, s *state) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go not on PATH; cannot run the Testcontainers module")
	}
	// The suite runs with test/e2e as its working directory.
	dir, err := filepath.Abs("testcontainers")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
		t.Skipf("no Testcontainers module at %s", dir)
	}
	cmd := exec.Command(goBin, "test", "-tags", "e2e", "-count=1", "-timeout", "10m", ".")
	cmd.Dir = dir
	cmd.Env = append(s.dockerEnv(), "DOCKER_HOST="+dockerHost)
	out, err := cmd.CombinedOutput()
	must(t, string(out), err, "go test (testcontainers module)")
	t.Logf("Testcontainers passed against the engine:\n%s", strings.TrimSpace(string(out)))
}

// stageAct runs a two-job GitHub Actions workflow with `act` against the engine
// (#144): a container job with a service container, and a job that uses the
// docker CLI inside the runner image. act talks to DOCKER_HOST directly, so it
// exercises container creation, networking between containers, and volume
// mounts of the workspace — the three things a local CI runner needs.
func stageAct(t *testing.T, s *state) {
	actBin, err := exec.LookPath("act")
	if err != nil {
		t.Skip("act not on PATH; install nektos/act to exercise this")
	}
	ws := filepath.Join(s.workDir, "actws")
	wf := filepath.Join(ws, ".github", "workflows")
	if err := os.MkdirAll(wf, 0o755); err != nil {
		t.Fatal(err)
	}
	const workflow = `name: build
on: [push]
jobs:
  container-job:
    runs-on: ubuntu-latest
    container: alpine:3.20
    services:
      redis:
        image: redis:7-alpine
    steps:
      - run: apk add --no-cache redis
      - run: redis-cli -h redis ping
`
	if err := os.WriteFile(filepath.Join(wf, "build.yml"), []byte(workflow), 0o644); err != nil {
		t.Fatal(err)
	}
	env := append(s.dockerEnv(), "DOCKER_HOST="+dockerHost)
	out, err := runEnv(t, env, 10*time.Minute, actBin, "-W", wf, "-j", "container-job",
		"-P", "ubuntu-latest=catthehacker/ubuntu:act-22.04")
	must(t, out, err, "act -j container-job")
	if !strings.Contains(out, "PONG") {
		t.Errorf("the service container never answered; act output:\n%s", out)
	}
}

// stageGitLabCILocal runs a GitLab pipeline through gitlab-ci-local against the
// engine (#144). `gitlab-runner exec` was removed in 17.0, so this is the only
// way to prove a GitLab-shaped pipeline locally without a GitLab instance.
func stageGitLabCILocal(t *testing.T, s *state) {
	bin, err := exec.LookPath("gitlab-ci-local")
	if err != nil {
		t.Skip("gitlab-ci-local not on PATH; npm i -g gitlab-ci-local to exercise this")
	}
	// It rsyncs the working tree into the job's build dir, through bash — on
	// Windows that means rsync must be on PATH or every job fails at setup.
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("gitlab-ci-local needs rsync on PATH (MSYS2/Cygwin provides one)")
	}
	ws := filepath.Join(s.workDir, "glws")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	const pipeline = `stages: [test]

unit:
  stage: test
  image: alpine:3.20
  script:
    - echo gitlab-ci-local-ok
`
	if err := os.WriteFile(filepath.Join(ws, ".gitlab-ci.yml"), []byte(pipeline), 0o644); err != nil {
		t.Fatal(err)
	}
	env := append(s.dockerEnv(), "DOCKER_HOST="+dockerHost)
	// Run from the workspace instead of passing --cwd: gitlab-ci-local 4.75
	// refuses an absolute --cwd ("Please use relative path"), and the working
	// directory is what every version reads by default (#612).
	cmd := exec.Command(bin, "unit")
	cmd.Env = env
	cmd.Dir = ws
	out, err := runBounded(cmd, 10*time.Minute, bin)
	must(t, out, err, "gitlab-ci-local unit")
	if !strings.Contains(out, "gitlab-ci-local-ok") {
		t.Errorf("the job did not run its script:\n%s", out)
	}
}

// stageDagger proves Dagger works against the engine (#151). Dagger
// provisions its own long-lived engine container over DOCKER_HOST, which is a
// different shape from act and gitlab-ci-local: nothing bind-mounts the
// socket, but a container has to survive between invocations.
func stageDagger(t *testing.T, s *state) {
	bin, err := exec.LookPath("dagger")
	if err != nil {
		t.Skip("dagger not on PATH; install the Dagger CLI to exercise this")
	}
	env := append(s.dockerEnv(), "DOCKER_HOST="+dockerHost, "DAGGER_NO_NAG=1")
	out, err := runEnv(t, env, 10*time.Minute, bin, "core", "container",
		"from", "--address=alpine:3.20",
		"with-exec", "--args=echo,dagger-on-skrog-ok", "stdout")
	must(t, out, err, "dagger core container")
	if !strings.Contains(out, "dagger-on-skrog-ok") {
		t.Errorf("the Dagger pipeline produced no output:\n%s", out)
	}
	// Its engine container should be on this engine, not somewhere else.
	ps, _ := dockerE(t, s, time.Minute, "ps", "--format", "{{.Image}}")
	if !strings.Contains(ps, "dagger") {
		t.Errorf("no dagger engine container on the suite's engine; ps:\n%s", ps)
	}
	defer func() {
		ids, _ := dockerE(t, s, time.Minute, "ps", "-aq", "--filter", "name=dagger-engine")
		for _, id := range strings.Fields(ids) {
			dockerE(t, s, 2*time.Minute, "rm", "-f", id)
		}
	}()
}

// stageBuildCache proves a BuildKit cache written through this engine can be
// imported again after the builder's own cache is wiped (#151) -- the property
// that lets a laptop and a runner share layers, and the reason the rootfs pins
// BuildKit rather than taking whatever is newest.
func stageBuildCache(t *testing.T, s *state) {
	if out, err := dockerE(t, s, time.Minute, "buildx", "version"); err != nil {
		t.Skipf("no buildx plugin with this docker CLI: %s", out)
	}
	ctx := filepath.Join(s.workDir, "bakectx")
	if err := os.MkdirAll(ctx, 0o755); err != nil {
		t.Fatal(err)
	}
	// A layer slow enough that a cache hit is unmistakable, and unique to this
	// run so a stale cache cannot fake it.
	marker := fmt.Sprintf("cache-proof-%d", time.Now().UnixNano())
	dockerfile := "FROM alpine:3.20\nRUN sleep 5 && echo " + marker + " > /marker\n"
	if err := os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte(dockerfile), 0o644); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(s.workDir, "buildcache")

	const builder = "skrog-e2e-cache"
	dockerE(t, s, time.Minute, "buildx", "rm", builder) // best effort
	if out, err := dockerE(t, s, 5*time.Minute, "buildx", "create", "--name", builder,
		"--driver", "docker-container"); err != nil {
		t.Skipf("cannot create a container builder on this engine: %s", out)
	}
	defer dockerE(t, s, 2*time.Minute, "buildx", "rm", builder)

	out, err := dockerE(t, s, 15*time.Minute, "buildx", "build", "--builder", builder,
		"--cache-to", "type=local,dest="+cache+",mode=max", ctx)
	must(t, out, err, "buildx build exporting a local cache")
	if _, err := os.Stat(cache); err != nil {
		t.Fatalf("no cache was exported to %s: %v", cache, err)
	}

	// Wipe the builder's own cache so the rebuild can only come from the
	// exported directory.
	if out, err := dockerE(t, s, 5*time.Minute, "buildx", "prune", "-af", "--builder", builder); err != nil {
		t.Fatalf("pruning the builder cache: %v\n%s", err, out)
	}
	start := time.Now()
	out, err = dockerE(t, s, 15*time.Minute, "buildx", "build", "--builder", builder,
		"--cache-from", "type=local,src="+cache, ctx)
	must(t, out, err, "buildx build importing the local cache")
	if !strings.Contains(out, "CACHED") {
		t.Errorf("rebuild did not report a cache hit after importing %s:\n%s", cache, out)
	}
	t.Logf("cache-imported rebuild took %s", time.Since(start).Round(time.Second))
}

// stageKind proves a Kubernetes cluster built out of containers works on this
// engine, and that a workload in it is reachable from Windows (#153). Skrog
// ships no Kubernetes; running kind is the whole claim, so this is the test
// that keeps it true.
//
// The cluster is configured with apiServerAddress 0.0.0.0 deliberately: WSL2
// mirrored networking only projects wildcard-bound listeners onto the Windows
// host, so kind's 127.0.0.1 default builds a cluster kubectl cannot reach.
func stageKind(t *testing.T, s *state) {
	kind, err := exec.LookPath("kind")
	if err != nil {
		t.Skip("kind not on PATH; install kind to exercise this")
	}
	kubectl, err := exec.LookPath("kubectl")
	if err != nil {
		t.Skip("kubectl not on PATH; install kubectl to exercise this")
	}

	const cluster = "skrog-e2e"
	const nodePort = "30089"
	dir := filepath.Join(s.workDir, "kind")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "kind.yaml")
	config := `kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
networking:
  apiServerAddress: "0.0.0.0"
nodes:
  - role: control-plane
    extraPortMappings:
      - containerPort: ` + nodePort + `
        hostPort: ` + nodePort + `
        listenAddress: "0.0.0.0"
        protocol: TCP
`
	if err := os.WriteFile(cfg, []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	kubeconfig := filepath.Join(dir, "kubeconfig")
	env := append(s.dockerEnv(), "DOCKER_HOST="+dockerHost, "KUBECONFIG="+kubeconfig)

	// Every step is timed and logged, on success too (#555): the 2026-10-20
	// nightly failed on a kubectl timeout on a runner that was slow throughout,
	// and nothing said where the time had gone. A slow night should show up in
	// the log before it becomes a failure.
	step := func(timeout time.Duration, name string, args ...string) (string, error) {
		t.Helper()
		start := time.Now()
		out, err := runEnv(t, env, timeout, name, args...)
		verdict := "ok"
		if err != nil {
			verdict = "FAILED"
		}
		t.Logf("kind step %-40s %8s  %s", filepath.Base(name)+" "+strings.Join(args[:min(2, len(args))], " "),
			time.Since(start).Round(100*time.Millisecond), verdict)
		return out, err
	}

	// Pulling the node image is the slow part; a first run can take minutes.
	out, err := step(15*time.Minute, kind, "create", "cluster",
		"--name", cluster, "--config", cfg, "--wait", "180s")
	if err != nil {
		dumpKindState(t, env, kubectl, s.docker, cluster)
		runEnv(t, env, 5*time.Minute, kind, "delete", "cluster", "--name", cluster)
		t.Fatalf("kind create cluster: %v\n%s", err, out)
	}
	defer runEnv(t, env, 5*time.Minute, kind, "delete", "cluster", "--name", cluster)
	// Registered after the delete, so it runs first: the state is gone once
	// the cluster is.
	defer func() {
		if t.Failed() {
			dumpKindState(t, env, kubectl, s.docker, cluster)
		}
	}()

	// kind's kubeconfig says https://0.0.0.0:6443 and that is what works from
	// Windows; rewriting it to 127.0.0.1 fails certificate verification.
	out, err = step(2*time.Minute, kubectl, "get", "nodes", "--no-headers")
	must(t, out, err, "kubectl get nodes")
	if !strings.Contains(out, "Ready") {
		t.Fatalf("no Ready node:\n%s", out)
	}

	svc := filepath.Join(dir, "web.yaml")
	manifest := `apiVersion: apps/v1
kind: Deployment
metadata: {name: web}
spec:
  replicas: 1
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      containers:
        - name: web
          image: nginx:alpine
---
apiVersion: v1
kind: Service
metadata: {name: web}
spec:
  type: NodePort
  selector: {app: web}
  ports:
    - port: 80
      targetPort: 80
      nodePort: ` + nodePort + `
`
	if err := os.WriteFile(svc, []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = step(2*time.Minute, kubectl, "apply", "-f", svc)
	must(t, out, err, "kubectl apply")
	out, err = step(5*time.Minute, kubectl, "rollout", "status", "deployment/web", "--timeout=240s")
	must(t, out, err, "kubectl rollout status")

	// The point of the whole stage: a pod answering on the Windows side.
	client := &http.Client{Timeout: 5 * time.Second}
	start := time.Now()
	deadline := start.Add(2 * time.Minute)
	for {
		resp, err := client.Get("http://127.0.0.1:" + nodePort + "/")
		if err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK && strings.Contains(string(body), "nginx") {
				t.Logf("kind step %-40s %8s  ok", "NodePort from Windows", time.Since(start).Round(100*time.Millisecond))
				t.Logf("NodePort %s served nginx from the cluster to Windows", nodePort)
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("NodePort %s never served from Windows (last error: %v)", nodePort, err)
		}
		time.Sleep(3 * time.Second)
	}
}

// dumpKindState logs what a failed kind stage needs to be diagnosed, before
// the cluster is torn down and the evidence with it (#555). Every command is
// bounded and best-effort: a cluster that failed may not answer at all, and
// the dump must not turn one failure into a hung suite.
func dumpKindState(t *testing.T, env []string, kubectl, docker, cluster string) {
	t.Helper()
	t.Log("---- kind diagnostics (the stage failed) ----")
	for _, c := range []struct {
		name string
		args []string
	}{
		{kubectl, []string{"get", "nodes,pods", "-A", "-o", "wide"}},
		{kubectl, []string{"get", "events", "-A", "--sort-by=.lastTimestamp"}},
		{kubectl, []string{"describe", "nodes"}},
		// Whatever is not up. Running pods that are not Ready show in the
		// listing above; describing every pod would bury the one that matters.
		{kubectl, []string{"describe", "pods", "-A", "--field-selector=status.phase!=Running,status.phase!=Succeeded"}},
		{docker, []string{"logs", "--tail", "200", cluster + "-control-plane"}},
	} {
		out, err := runEnv(t, env, time.Minute, c.name, c.args...)
		t.Logf("$ %s %s (err: %v)\n%s", filepath.Base(c.name), strings.Join(c.args, " "), err, out)
	}
	t.Log("---- end kind diagnostics ----")
}

func stageExec(t *testing.T, s *state) {
	if out, err := dockerE(t, s, 2*time.Minute, "run", "-d", "--name", "e2e-exec",
		"alpine:latest", "sleep", "300"); err != nil {
		t.Fatalf("starting container: %v\n%s", err, out)
	}
	defer dockerE(t, s, time.Minute, "rm", "-f", "e2e-exec")

	out, err := dockerE(t, s, time.Minute, "exec", "e2e-exec", "sh", "-c", "echo exec-$(hostname)")
	must(t, out, err, "docker exec")
	if !strings.HasPrefix(out, "exec-") {
		t.Errorf("exec output = %q", out)
	}
	// A real interactive TTY (exec -it, Ctrl-C on logs -f) cannot be driven
	// from a test binary without a ConPTY harness; that stays the documented
	// manual check from #11.
}

func stageStdinPipe(t *testing.T, s *state) {
	// #57: piping into an interactive container must return, not hang. The CLI
	// signals stdin-EOF by half-closing its named-pipe connection, which only
	// works because the bridge serves the pipe in message mode; a byte-mode
	// pipe swallows the CloseWrite and the container blocks on stdin forever.
	// The bounded timeout in dockerStdin turns a regression into a failure
	// rather than a hung suite.
	const payload = "line-one\nline-two\nline-three\n"

	got, err := dockerStdin(t, s, payload, 45*time.Second, "run", "-i", "--rm", "alpine:latest", "cat")
	must(t, got, err, "docker run -i cat (stdin round-trip)")
	if got != strings.TrimRight(payload, "\n") {
		t.Errorf("run -i cat returned %q, want the piped payload", got)
	}

	// exec -i into a running container is the same half-close path.
	if out, err := dockerE(t, s, 2*time.Minute, "run", "-d", "--name", "e2e-stdin",
		"alpine:latest", "sleep", "300"); err != nil {
		t.Fatalf("starting container: %v\n%s", err, out)
	}
	defer dockerE(t, s, time.Minute, "rm", "-f", "e2e-stdin")

	got, err = dockerStdin(t, s, payload, 45*time.Second, "exec", "-i", "e2e-stdin", "wc", "-l")
	must(t, got, err, "docker exec -i wc -l (stdin round-trip)")
	if strings.TrimSpace(got) != "3" {
		t.Errorf("exec -i wc -l counted %q lines, want 3 (stdin EOF did not propagate)", got)
	}
}

// dockerStdin runs docker against the suite's engine with a string on stdin,
// bounded by timeout so a stdin-EOF regression fails instead of hanging.
func dockerStdin(t *testing.T, s *state, stdin string, timeout time.Duration, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(s.docker, args...)
	cmd.Env = s.dockerEnv()
	cmd.Stdin = strings.NewReader(stdin)
	out, err := runBounded(cmd, timeout, "docker "+strings.Join(args, " "))
	if errors.Is(err, errTimedOut) {
		err = fmt.Errorf("%w (stdin EOF likely not propagating)", err)
	}
	return out, err
}

func stageLogsFollow(t *testing.T, s *state) {
	if out, err := dockerE(t, s, 2*time.Minute, "run", "-d", "--name", "e2e-logs",
		"alpine:latest", "sh", "-c", "i=0; while true; do echo line-$i; i=$((i+1)); sleep 1; done"); err != nil {
		t.Fatalf("starting logger: %v\n%s", err, out)
	}
	defer dockerE(t, s, time.Minute, "rm", "-f", "e2e-logs")

	// Follow for a bounded window; receiving multiple distinct lines proves
	// incremental streaming rather than buffer-until-close.
	cmd := exec.Command(s.docker, "logs", "-f", "e2e-logs")
	cmd.Env = s.dockerEnv()
	var stderrBuf strings.Builder
	cmd.Stderr = &stderrBuf
	outPipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cmd.Process.Kill()
		cmd.Wait()
	}()

	buf := make([]byte, 4096)
	collected := ""
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) && strings.Count(collected, "line-") < 3 {
		n, err := outPipe.Read(buf)
		if n > 0 {
			collected += string(buf[:n])
		}
		if err != nil {
			break
		}
	}
	if got := strings.Count(collected, "line-"); got < 3 {
		t.Errorf("logs -f streamed %d lines in 20s, want >= 3:\n%s", got, collected)
	}
}

func stageCompose(t *testing.T, s *state) {
	if _, err := run(t, 30*time.Second, s.docker, "compose", "version"); err != nil {
		t.Skip("docker compose plugin not available on this machine")
	}

	dir := t.TempDir()
	// Healthcheck-gated depends_on and a Windows-path bind: the two compose
	// behaviours PLAN §05 names, in the smallest stack that has both.
	compose := `
services:
  db:
    image: alpine:latest
    command: sh -c "touch /tmp/ready && sleep 300"
    healthcheck:
      test: ["CMD", "test", "-f", "/tmp/ready"]
      interval: 2s
      retries: 15
  app:
    image: alpine:latest
    depends_on:
      db:
        condition: service_healthy
    volumes:
      - ./shared:/shared
    command: sh -c "cat /shared/input.txt && echo compose-ran > /shared/output.txt"
`
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(compose), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "shared"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "shared", "input.txt"), []byte("compose-input"), 0o644); err != nil {
		t.Fatal(err)
	}

	composeCmd := func(timeout time.Duration, args ...string) (string, error) {
		cmd := exec.Command(s.docker, append([]string{"compose"}, args...)...)
		cmd.Dir = dir
		cmd.Env = s.dockerEnv()
		return runBounded(cmd, timeout, "compose")
	}

	defer composeCmd(3*time.Minute, "down", "--timeout", "5")

	out, err := composeCmd(5*time.Minute, "up", "--abort-on-container-exit", "--exit-code-from", "app")
	must(t, out, err, "compose up")

	got, err := os.ReadFile(filepath.Join(dir, "shared", "output.txt"))
	if err != nil {
		t.Fatalf("app never wrote through the bind mount: %v\ncompose output:\n%s", err, out)
	}
	if !strings.Contains(string(got), "compose-ran") {
		t.Errorf("output.txt = %q", got)
	}
}

func stageIdle(t *testing.T, s *state) {
	// The #41 story end to end: configure a short idle timeout, watch the
	// supervisor stop the quiet engine (status says idle, exit 0 — "stopped
	// by design" is not an error), then have one docker command wake it.
	out, err := run(t, 30*time.Second, s.skrog, "config",
		"--state-dir", s.stateDir, "set", "idle-timeout", "15s")
	must(t, out, err, "skrog config set idle-timeout")
	defer func() {
		out, err := run(t, 30*time.Second, s.skrog, "config",
			"--state-dir", s.stateDir, "set", "idle-timeout", "off")
		must(t, out, err, "skrog config set idle-timeout off")
	}()

	statusJSON := func() (engine string, exit int) {
		t.Helper()
		out, err := run(t, 30*time.Second, s.skrog, "status", "--state-dir", s.stateDir, "--json")
		if err != nil {
			return "", 1
		}
		var st struct {
			Engine string `json:"engine"`
		}
		if jerr := json.Unmarshal([]byte(out), &st); jerr != nil {
			t.Fatalf("status --json unparseable: %v\n%s", jerr, out)
		}
		return st.Engine, 0
	}

	// Idle within: 15s quiet + a few 3s ticks + the stop itself. Nothing here
	// touches the engine while polling — a docker call each iteration would
	// itself reset the quiet window ("open client connections") and never let
	// the engine idle; status reads host-side files only.
	deadline := time.Now().Add(90 * time.Second)
	for {
		engine, _ := statusJSON()
		if engine == "idle" {
			break
		}
		if time.Now().After(deadline) {
			// The supervisor logs why each idle stop was deferred, including —
			// when a container vetoes — the names busyProbe saw.
			logBytes, _ := os.ReadFile(filepath.Join(s.stateDir, "proxy-e2e.log"))
			tail := string(logBytes)
			if len(tail) > 4000 {
				tail = tail[len(tail)-4000:]
			}
			ps, _ := dockerE(t, s, 30*time.Second, "ps", "-a", "--format", "{{.Names}} {{.Status}}")
			t.Fatalf("engine did not idle-stop within 90s; status reports %q\ncontainers (ps -a):\n%s\nsupervisor log tail:\n%s", engine, ps, tail)
		}
		time.Sleep(2 * time.Second)
	}
	t.Log("engine idle-stopped; status reports it as such")

	// `skrog status` must treat idle as healthy: exit 0.
	if out, err := run(t, 30*time.Second, s.skrog, "status", "--state-dir", s.stateDir); err != nil {
		t.Errorf("status exited non-zero on an idle engine (stopped by design is not broken):\n%s", out)
	}

	// The whole point of idling is reclaiming the VM's RAM, and #82 found the
	// health probe itself booting the stopped distro on every tick and status
	// poll. Hammer status a few times, give a couple of supervisor ticks a
	// chance to misbehave, then require the distro to still be Stopped.
	for i := 0; i < 3; i++ {
		run(t, 30*time.Second, s.skrog, "status", "--state-dir", s.stateDir, "--json")
	}
	time.Sleep(7 * time.Second) // > two supervisor ticks
	list, _ := run(t, 30*time.Second, "wsl.exe", "--list", "--verbose")
	for _, line := range strings.Split(strings.ReplaceAll(list, "\x00", ""), "\n") {
		if strings.Contains(line, distro) && strings.Contains(line, "Running") {
			t.Errorf("distro %q is running again while idle-stopped — a health probe booted it (#82): %s", distro, strings.TrimSpace(line))
		}
	}

	// One docker command is the wake-up: it pays the cold start and works.
	began := time.Now()
	out, err = dockerE(t, s, 2*time.Minute, "version", "--format", "{{.Server.Version}}")
	must(t, out, err, "docker version against an idle engine")
	t.Logf("cold start: docker version answered %q in %s", out, time.Since(began).Round(100*time.Millisecond))

	if engine, _ := statusJSON(); engine != "running" {
		t.Errorf("engine is %q after the on-demand wake, want running", engine)
	}
}

// needUbuntu skips a stage that wires the Ubuntu distro when there is none,
// or when it carries someone's real integration.
func needUbuntu(t *testing.T) {
	t.Helper()
	list, _ := run(t, 30*time.Second, "wsl.exe", "--list", "--quiet")
	if !strings.Contains(strings.ReplaceAll(list, "\x00", ""), "Ubuntu") {
		// CI installs one and says so. Without this a failed install read as
		// a pass, and for as long as the runner had no Ubuntu every nightly
		// skipped this stage unnoticed.
		if os.Getenv("SKROG_E2E_REQUIRE_UBUNTU") != "" {
			t.Fatalf("SKROG_E2E_REQUIRE_UBUNTU is set and there is no Ubuntu distro:\n%s", list)
		}
		t.Skip("no Ubuntu distro to integrate against")
	}
	// Never clobber a real integration: if the user's Ubuntu already carries
	// the profile script, the stage's --remove would delete theirs.
	if _, err := run(t, 30*time.Second, "wsl.exe", "-d", "Ubuntu",
		"--", "test", "-f", "/etc/profile.d/skrog.sh"); err == nil {
		t.Skip("Ubuntu already has a skrog integration; not touching it")
	}
}

// inUbuntu runs a script in Ubuntu's login shell, as user or, for "", as its
// default user.
func inUbuntu(t *testing.T, user, script string) (string, error) {
	t.Helper()
	args := []string{"-d", "Ubuntu"}
	if user != "" {
		args = append(args, "-u", user)
	}
	return run(t, 2*time.Minute, "wsl.exe", append(args, "--exec", "bash", "-lc", script)...)
}

// stageDistroFilesShutdown is the case restoring a distro's files exists for
// (#702): `wsl --shutdown` takes the bind that shows them to the engine, and
// the containers using them come back with the engine. One comes back by its
// restart policy; the other, on a volume, is started from Windows. Neither
// start comes from Ubuntu, which used to be the only one that worked.
func stageDistroFilesShutdown(t *testing.T, s *state) {
	needUbuntu(t)
	if _, err := inUbuntu(t, "", "command -v curl"); err != nil {
		if os.Getenv("SKROG_E2E_REQUIRE_UBUNTU") != "" {
			t.Fatalf("SKROG_E2E_REQUIRE_UBUNTU is set and Ubuntu has no curl: %v", err)
		}
		t.Skip("no curl in Ubuntu to reach the engine with")
	}
	const policy, manual, volume = "skrog-e2e-policy", "skrog-e2e-manual", "skrog-e2e-shutdown"
	bootID := func() string {
		t.Helper()
		out, err := run(t, time.Minute, "wsl.exe", "-d", distro, "--exec", "cat", "/proc/sys/kernel/random/boot_id")
		must(t, out, err, "reading the VM's boot id")
		return out
	}

	out, err := run(t, time.Minute, s.skrog, "wsl-integrate", "--state-dir", s.stateDir, "Ubuntu")
	must(t, out, err, "skrog wsl-integrate Ubuntu")
	defer run(t, time.Minute, s.skrog, "wsl-integrate", "--state-dir", s.stateDir, "--remove", "Ubuntu")
	defer inUbuntu(t, "", `rm -rf "$HOME/skrog-e2e-shutdown"`)
	defer dockerE(t, s, time.Minute, "volume", "rm", "-f", volume)
	defer dockerE(t, s, time.Minute, "rm", "-f", policy, manual)

	out, err = dockerE(t, s, 3*time.Minute, "pull", "alpine:latest")
	must(t, out, err, "pulling alpine")
	out, err = inUbuntu(t, "", `set -e
d=$HOME/skrog-e2e-shutdown; rm -rf "$d"; mkdir -p "$d"; echo from-ubuntu > "$d/in"
c() { curl -sS --fail-with-body --max-time 60 --unix-socket "${DOCKER_HOST#unix://}" -H 'Content-Type: application/json' "$@"; }
c -d '{"Name":"`+volume+`","Driver":"local","DriverOpts":{"type":"none","o":"bind","device":"'"$d"'"}}' http://localhost/volumes/create
c -d '{"Image":"alpine:latest","Cmd":["sleep","100000"],"HostConfig":{"Init":true,"RestartPolicy":{"Name":"always"},"Binds":["'"$d"':/t"]}}' 'http://localhost/containers/create?name=`+policy+`'
c -d '{"Image":"alpine:latest","Cmd":["sleep","100000"],"HostConfig":{"Init":true,"Binds":["`+volume+`:/t"]}}' 'http://localhost/containers/create?name=`+manual+`'
c -X POST http://localhost/containers/`+policy+`/start
sync`)
	must(t, out, err, "creating the containers from Ubuntu")
	out, err = dockerE(t, s, time.Minute, "exec", policy, "cat", "/t/in")
	if err != nil || out != "from-ubuntu" {
		t.Fatalf("before the shutdown the container reads %q (%v); want from-ubuntu", out, err)
	}

	before := bootID()
	if out, err := run(t, 2*time.Minute, "wsl.exe", "--shutdown"); err != nil {
		t.Fatalf("wsl --shutdown: %v\n%s", err, out)
	}
	out, err = run(t, 5*time.Minute, s.skrog, "start", "--state-dir", s.stateDir)
	must(t, out, err, "skrog start after wsl --shutdown")
	if after := bootID(); after == before {
		t.Fatalf("the VM was not restarted (boot id %s), so this tests nothing", after)
	}

	out, err = dockerE(t, s, time.Minute, "exec", policy, "cat", "/t/in")
	if err != nil || out != "from-ubuntu" {
		t.Errorf("after wsl --shutdown, the container its restart policy started reads %q (%v); want from-ubuntu", out, err)
	}
	out, err = dockerE(t, s, time.Minute, "start", manual)
	if err != nil {
		t.Errorf("docker start from Windows after wsl --shutdown: %v\n%s", err, out)
	}
	out, err = dockerE(t, s, time.Minute, "exec", manual, "sh", "-c", "cat /t/in && echo from-container > /t/out && sync")
	if err != nil || out != "from-ubuntu" {
		t.Errorf("after wsl --shutdown, the container started from Windows reads %q (%v); want from-ubuntu", out, err)
	}
	if out, err := inUbuntu(t, "", `cat "$HOME/skrog-e2e-shutdown/out"`); err != nil || out != "from-container" {
		t.Errorf("Ubuntu reads %q (%v); want what the container wrote", out, err)
	}
}

func stageWSLIntegrate(t *testing.T, s *state) {
	// #42 and #656 end to end, against a real second distro: wsl-integrate
	// wires a target distro through the gated relay by default, or through
	// the engine socket shared at /mnt/wsl/<distro>/docker.sock with
	// --raw-socket, which is the only time that share exists; --remove
	// unwires cleanly and withdraws it.
	requireUbuntu := os.Getenv("SKROG_E2E_REQUIRE_UBUNTU") != ""
	needUbuntu(t)

	// The engine socket is shared at /mnt/wsl only while a distro uses
	// --raw-socket (#656): nothing is integrated yet, so it must be absent.
	sock := "/mnt/wsl/" + distro + "/docker.sock"
	shared := func() bool {
		_, err := run(t, 30*time.Second, "wsl.exe", "-d", "Ubuntu", "--", "test", "-e", sock)
		return err == nil
	}
	if shared() {
		t.Errorf("%s is shared with no raw-socket integration", sock)
	}
	_, curlErr := run(t, 30*time.Second, "wsl.exe", "-d", "Ubuntu", "--", "sh", "-c", "command -v curl")
	if requireUbuntu && curlErr != nil {
		t.Fatalf("SKROG_E2E_REQUIRE_UBUNTU is set and Ubuntu has no curl, which most of this stage needs: %v", curlErr)
	}

	// The default transport is gated: skrog-relay in Ubuntu, through
	// skrog.exe and this suite's supervisor. A login shell must start the
	// relay and reach the engine through it, with no share in sight.
	out, err := run(t, time.Minute, s.skrog, "wsl-integrate", "--state-dir", s.stateDir, "Ubuntu")
	must(t, out, err, "skrog wsl-integrate Ubuntu")
	defer run(t, time.Minute, s.skrog, "wsl-integrate", "--state-dir", s.stateDir, "--remove", "Ubuntu")
	if out, err := run(t, 30*time.Second, "wsl.exe", "-d", "Ubuntu",
		"--", "cat", "/etc/profile.d/skrog.sh"); err != nil || !strings.Contains(out, "skrog-relay") {
		t.Errorf("gated profile script wrong or missing (%v):\n%s", err, out)
	}
	if curlErr == nil {
		// --exec, here and below: after "--" wsl.exe passes the line through the
		// distro's default shell first, which expands every $variable in the
		// script to nothing before bash sees it.
		out, err := run(t, time.Minute, "wsl.exe", "-d", "Ubuntu", "--exec", "bash", "-lc",
			`curl -s --max-time 30 --unix-socket "${DOCKER_HOST#unix://}" http://localhost/_ping`)
		if err != nil || out != "OK" {
			t.Errorf("engine ping through the gated relay = %q (%v); want OK", out, err)
		}

		// A bind of the distro's own path mounts THAT file, not an empty
		// directory dockerd makes in the engine distro (#656): the container
		// copies in to out, and Ubuntu must see out. curl, because Ubuntu on
		// the runner has no docker CLI.
		if out, err := dockerE(t, s, 3*time.Minute, "pull", "alpine:latest"); err != nil {
			t.Fatalf("pulling alpine: %v\n%s", err, out)
		}
		out, err = run(t, 3*time.Minute, "wsl.exe", "-d", "Ubuntu", "--exec", "bash", "-lc", `set -e
d=$HOME/skrog-e2e-bind; rm -rf "$d"; mkdir -p "$d"; echo from-ubuntu > "$d/in"
s=${DOCKER_HOST#unix://}; c() { curl -s --max-time 60 --unix-socket "$s" "$@"; }
id=$(c -H 'Content-Type: application/json' -d '{"Image":"alpine:latest","Cmd":["sh","-c","cat /t/in > /t/out"],"HostConfig":{"Binds":["'"$d"':/t"]}}' http://localhost/containers/create | sed -n 's/.*"Id":"\([0-9a-f]*\)".*/\1/p')
[ -n "$id" ] || { echo "create failed"; exit 1; }
c -X POST "http://localhost/containers/$id/start" >/dev/null
c -X POST "http://localhost/containers/$id/wait" >/dev/null
c -X DELETE "http://localhost/containers/$id" >/dev/null
cat "$d/out" 2>/dev/null || echo "no out file"; rm -rf "$d"`)
		if err != nil || !strings.HasSuffix(out, "from-ubuntu") {
			t.Errorf("bind of Ubuntu's own path from the gated distro = %q (%v); want from-ubuntu", out, err)
		}

		// The same through a local volume bound to the distro's path. The
		// mount that shows Ubuntu's files is taken down between create and
		// start, as `wsl --shutdown` would, so the start has to restore it.
		// Past the 10 s for which a made mount is trusted.
		out, err = run(t, 3*time.Minute, "wsl.exe", "-d", "Ubuntu", "--exec", "bash", "-lc", `set -e
d=$HOME/skrog-e2e-vol; rm -rf "$d"; mkdir -p "$d"; echo from-ubuntu > "$d/in"
s=${DOCKER_HOST#unix://}; c() { curl -s --max-time 60 --unix-socket "$s" "$@"; }
j='Content-Type: application/json'
c -H "$j" -d '{"Name":"skrog-e2e-vol","Driver":"local","DriverOpts":{"type":"none","o":"bind","device":"'"$d"'"}}' http://localhost/volumes/create >/dev/null
id=$(c -H "$j" -d '{"Image":"alpine:latest","Cmd":["sh","-c","cat /t/in > /t/out"],"HostConfig":{"Binds":["skrog-e2e-vol:/t"]}}' http://localhost/containers/create | sed -n 's/.*"Id":"\([0-9a-f]*\)".*/\1/p')
[ -n "$id" ] || { echo "create failed"; exit 1; }
wsl.exe -d Ubuntu -u root -- umount /mnt/wsl/skrog/mounts/Ubuntu; sleep 11
c -X POST "http://localhost/containers/$id/start"
c -X POST "http://localhost/containers/$id/wait" >/dev/null
c -X DELETE "http://localhost/containers/$id" >/dev/null
c -X DELETE http://localhost/volumes/skrog-e2e-vol >/dev/null
cat "$d/out" 2>/dev/null || echo "no out file"; rm -rf "$d"`)
		if err != nil || !strings.HasSuffix(out, "from-ubuntu") {
			t.Errorf("volume on Ubuntu's own path from the gated distro = %q (%v); want from-ubuntu", out, err)
		}

		// An absolute symlink in Ubuntu leads to Ubuntu's file, not to that
		// path in the engine distro (#656): as the source itself, on the way
		// to it, and as a volume's device.
		out, err = run(t, 3*time.Minute, "wsl.exe", "-d", "Ubuntu", "--exec", "bash", "-lc", `set -e
d=$HOME/skrog-e2e-link; rm -rf "$d"; mkdir -p "$d/real/sub"; echo from-ubuntu > "$d/real/in"; echo from-sub > "$d/real/sub/in"; ln -s "$d/real" "$d/link"
c() { curl -sS --fail-with-body --max-time 60 --unix-socket "${DOCKER_HOST#unix://}" -H 'Content-Type: application/json' "$@"; }
c -d '{"Name":"skrog-e2e-link","Driver":"local","DriverOpts":{"type":"none","o":"bind","device":"'"$d"'/link"}}' http://localhost/volumes/create >/dev/null
id=$(c -d '{"Image":"alpine:latest","Cmd":["sh","-c","cat /a/in /b/in /v/in > /a/out"],"HostConfig":{"Binds":["'"$d"'/link:/a","'"$d"'/link/sub:/b","skrog-e2e-link:/v"]}}' http://localhost/containers/create | sed -n 's/.*"Id":"\([0-9a-f]*\)".*/\1/p')
c -X POST "http://localhost/containers/$id/start"
c -X POST "http://localhost/containers/$id/wait" >/dev/null
c -X DELETE "http://localhost/containers/$id"
c -X DELETE http://localhost/volumes/skrog-e2e-link
echo $(cat "$d/real/out" 2>/dev/null || echo "no out file"); rm -rf "$d"`)
		if err != nil || !strings.HasSuffix(out, "from-ubuntu from-sub from-ubuntu") {
			t.Errorf("paths through an absolute symlink in Ubuntu = %q (%v); want from-ubuntu from-sub from-ubuntu", out, err)
		}
	}
	if shared() {
		t.Errorf("%s is shared although Ubuntu is gated", sock)
	}
	if curlErr == nil {
		checkDistroMountsRestored(t, s)
	}

	// --raw-socket publishes the share at once, and it must answer as the
	// ORDINARY user (not root): the point of the raw transport is
	// docker-without-sudo, which needs the 0666 the provisioner sets. A dead
	// inode also passes test -S, so the ping is the real check.
	out, err = run(t, time.Minute, s.skrog, "wsl-integrate", "--state-dir", s.stateDir, "--raw-socket", "Ubuntu")
	must(t, out, err, "skrog wsl-integrate --raw-socket Ubuntu")
	if out, err := run(t, 30*time.Second, "wsl.exe", "-d", "Ubuntu",
		"--", "test", "-S", sock); err != nil {
		t.Errorf("shared socket %s not visible from Ubuntu after --raw-socket: %v\n%s", sock, err, out)
	}
	if curlErr != nil {
		t.Log("curl absent in Ubuntu; socket presence checked but not exercised")
	} else {
		out, err := run(t, 30*time.Second, "wsl.exe", "-d", "Ubuntu", "--",
			"curl", "-s", "--max-time", "10", "--unix-socket", sock, "http://localhost/_ping")
		if err != nil || out != "OK" {
			t.Errorf("engine ping from Ubuntu as the ordinary user = %q (%v); want OK — the shared socket must be user-accessible, not root-only", out, err)
		}
	}
	if out, err := run(t, 30*time.Second, "wsl.exe", "-d", "Ubuntu",
		"--", "cat", "/etc/profile.d/skrog.sh"); err != nil || !strings.Contains(out, sock) {
		t.Errorf("raw profile script wrong or missing (%v):\n%s", err, out)
	}

	out, err = run(t, time.Minute, s.skrog, "wsl-integrate", "--state-dir", s.stateDir, "--remove", "Ubuntu")
	must(t, out, err, "skrog wsl-integrate --remove")
	if _, err := run(t, 30*time.Second, "wsl.exe", "-d", "Ubuntu",
		"--", "test", "-f", "/etc/profile.d/skrog.sh"); err == nil {
		t.Error("profile script still present after --remove")
	}
	if shared() {
		t.Errorf("%s still shared after the last raw-socket integration was removed", sock)
	}
}

// distroFilesCheck returns the status of doctor's distro-files check, and all
// of its text.
func distroFilesCheck(t *testing.T, s *state) (status, text string) {
	t.Helper()
	// It exits non-zero for any failed check, some of which are the runner's.
	out, _ := run(t, 2*time.Minute, s.skrog, "doctor", "--json", "--state-dir", s.stateDir)
	var rep struct {
		Results []struct {
			Name, Status, Summary, Remedy string
			Detail                        []string
		}
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("doctor --json unparseable: %v\n%s", err, out)
	}
	for _, r := range rep.Results {
		if r.Name == "distro-files" {
			return r.Status, r.Summary + "\n" + strings.Join(r.Detail, "\n") + "\n" + r.Remedy
		}
	}
	return "", "no such check"
}

// checkDistroMountsRestored covers what `wsl --shutdown` does to a container
// using a gated distro's files: the bind that shows them to the engine is
// gone, and dockerd starts the container by itself, from no client at all.
// The unmount with the engine stopped stands in for the shutdown,
// which stageDistroFilesShutdown does for real.
func checkDistroMountsRestored(t *testing.T, s *state) {
	t.Helper()
	const name = "skrog-e2e-restart"
	ubuntu := func(user, script string) (string, error) { return inUbuntu(t, user, script) }
	skrog := func(args ...string) {
		t.Helper()
		out, err := run(t, 5*time.Minute, s.skrog, append(args[:1:1], append([]string{"--state-dir", s.stateDir}, args[1:]...)...)...)
		must(t, out, err, "skrog "+strings.Join(args, " "))
	}
	loseMount := func() {
		t.Helper()
		out, err := ubuntu("root", `m=/mnt/wsl/skrog/mounts/Ubuntu; umount "$m" && rmdir "$m" && ! grep -qF " $m " /proc/self/mounts`)
		must(t, out, err, "taking down the bind of Ubuntu's root")
	}
	defer ubuntu("", `rm -rf "$HOME/skrog-e2e-restart"`)
	defer dockerE(t, s, time.Minute, "rm", "-f", name)

	out, err := ubuntu("", `set -e
d=$HOME/skrog-e2e-restart; rm -rf "$d"; mkdir -p "$d"; echo from-ubuntu > "$d/in"
c() { curl -sS --fail-with-body --max-time 60 --unix-socket "${DOCKER_HOST#unix://}" "$@"; }
c -H 'Content-Type: application/json' -d '{"Image":"alpine:latest","Cmd":["sleep","100000"],"HostConfig":{"Init":true,"RestartPolicy":{"Name":"always"},"Binds":["'"$d"':/t"]}}' 'http://localhost/containers/create?name=`+name+`'
c -X POST http://localhost/containers/`+name+`/start`)
	must(t, out, err, "starting a container with a restart policy from Ubuntu")

	skrog("stop")
	loseMount()
	skrog("start")
	out, err = dockerE(t, s, time.Minute, "exec", name, "cat", "/t/in")
	if err != nil || out != "from-ubuntu" {
		t.Errorf("after an engine start, the restarted container reads %q (%v); want from-ubuntu", out, err)
	}

	// Nothing but the restore needs Ubuntu, so WSL may stop it under the
	// container, as it does an idle distro. Terminated here, because on the
	// runner it did not go idle within 90 s. The container must keep its
	// files: a read has to come from Ubuntu's disk, not the page cache, and a
	// write has to reach it.
	out, err = run(t, time.Minute, "wsl.exe", "--terminate", "Ubuntu")
	must(t, out, err, "wsl --terminate Ubuntu")
	time.Sleep(5 * time.Second) // let WSL finish with its disk
	if list, err := run(t, 30*time.Second, "wsl.exe", "--list", "--running", "--quiet"); err != nil || strings.Contains(list, "Ubuntu") {
		t.Errorf("Ubuntu is still running after --terminate (%v):\n%s", err, list)
	}
	out, err = run(t, time.Minute, "wsl.exe", "-d", distro, "-u", "root", "--exec", "sh", "-c", "sync; echo 3 > /proc/sys/vm/drop_caches")
	must(t, out, err, "dropping the VM's page cache")
	out, err = dockerE(t, s, time.Minute, "exec", name, "cat", "/t/in")
	if err != nil || out != "from-ubuntu" {
		t.Errorf("with Ubuntu stopped, the container reads %q (%v); want from-ubuntu", out, err)
	}
	out, err = dockerE(t, s, time.Minute, "exec", name, "sh", "-c", "echo late > /t/late && sync && cat /t/late")
	if err != nil || out != "late" {
		t.Errorf("with Ubuntu stopped, writing = %q (%v)", out, err)
	}
	if out, err := ubuntu("", `cat "$HOME/skrog-e2e-restart/late"; echo back > "$HOME/skrog-e2e-restart/back"`); err != nil || out != "late" {
		t.Errorf("Ubuntu reads %q (%v) after it started again; want the container's write", out, err)
	}
	// And the two still share one filesystem once Ubuntu is back.
	out, err = dockerE(t, s, time.Minute, "exec", name, "cat", "/t/back")
	if err != nil || out != "back" {
		t.Errorf("the container reads %q (%v) of what Ubuntu wrote after it started again; want back", out, err)
	}

	// Where the files cannot be made visible, here because Ubuntu is no
	// longer integrated, the container must fail rather than run on an empty
	// directory. Integrating it again brings the container back.
	skrog("stop")
	skrog("wsl-integrate", "--remove", "Ubuntu")
	skrog("start")
	if out, err := dockerE(t, s, time.Minute, "start", name); err == nil {
		ls, _ := dockerE(t, s, time.Minute, "exec", name, "ls", "-la", "/t")
		t.Errorf("a container started without Ubuntu's files (%s); /t holds:\n%s", out, ls)
	} else {
		t.Logf("refused, as it should be: %s", out)
	}
	// Docker's error does not say why; doctor has to.
	if st, all := distroFilesCheck(t, s); st != "warn" || !strings.Contains(all, "container "+name) || !strings.Contains(all, "wsl-integrate Ubuntu") {
		t.Errorf("doctor's distro-files check = %q, want a warning naming the container and the fix:\n%s", st, all)
	}
	skrog("wsl-integrate", "Ubuntu")
	skrog("stop")
	skrog("start")
	dockerE(t, s, time.Minute, "start", name)
	out, err = dockerE(t, s, time.Minute, "exec", name, "cat", "/t/in")
	if err != nil || out != "from-ubuntu" {
		t.Errorf("after integrating Ubuntu again the container reads %q (%v); want from-ubuntu", out, err)
	}
	if st, all := distroFilesCheck(t, s); st != "ok" {
		t.Errorf("doctor's distro-files check = %q after the recovery, want ok:\n%s", st, all)
	}
}

func stageMigrate(t *testing.T, s *state) {
	// #43 end to end against real Docker Desktop: seed a distinctive image and
	// a volume with known contents in Desktop, migrate ONLY those into the
	// Skrog engine (--only keeps this from copying the developer's whole
	// Desktop), and prove they arrived intact while Desktop is untouched.
	if !s.ddWorkedBefore {
		t.Skip("Docker Desktop was not serving before the suite; nothing to migrate from")
	}
	const (
		probeImg = "alpine:3.19"
		probeVol = "skrog-e2e-migrate-probe"
		marker   = "skrog-e2e-migrate-marker"
	)
	// Seed Desktop. Cleaned up regardless of outcome.
	if out, err := s.runDocker(t, 3*time.Minute, "--context", "desktop-linux", "pull", probeImg); err != nil {
		t.Skipf("cannot pull %s into Desktop (%v): %s", probeImg, err, out)
	}
	s.runDocker(t, 30*time.Second, "--context", "desktop-linux", "volume", "rm", "-f", probeVol)
	vout, verr := s.runDocker(t, 30*time.Second, "--context", "desktop-linux", "volume", "create", probeVol)
	must(t, vout, verr, "create source volume")
	defer s.runDocker(t, 30*time.Second, "--context", "desktop-linux", "volume", "rm", "-f", probeVol)
	sout, serr := s.runDocker(t, time.Minute, "--context", "desktop-linux", "run", "--rm",
		"-v", probeVol+":/d", probeImg, "sh", "-c", "echo "+marker+" > /d/marker.txt")
	must(t, sout, serr, "seed source volume")

	// Migrate just the probe items into the suite's engine. hostEnv puts
	// docker's dir on PATH so the credential helper resolves for the pull of
	// the tar-helper image — the environment a real migrate already has.
	out, err := runEnv(t, s.hostEnv(), 5*time.Minute, s.skrog, "migrate", "--from-desktop",
		"--only", probeImg, "--only", probeVol, "--state-dir", s.stateDir,
		"--docker", s.docker, "--docker-host", dockerHost)
	must(t, out, err, "skrog migrate")

	// Image arrived.
	if got, err := dockerE(t, s, time.Minute, "images", probeImg, "--format", "{{.Repository}}:{{.Tag}}"); err != nil || got == "" {
		t.Errorf("migrated image not on the Skrog engine: %q (%v)", got, err)
	}
	// Volume arrived with its contents intact — the real proof, not just presence.
	got, err := dockerE(t, s, time.Minute, "run", "--rm", "-v", probeVol+":/d", probeImg, "cat", "/d/marker.txt")
	if err != nil || got != marker {
		t.Errorf("migrated volume content = %q (%v), want %q", got, err, marker)
	}

	// Desktop is untouched: the source volume and its data still there.
	if src, err := s.runDocker(t, time.Minute, "--context", "desktop-linux", "run", "--rm",
		"-v", probeVol+":/d", probeImg, "cat", "/d/marker.txt"); err != nil || src != marker {
		t.Errorf("source volume changed by migration: %q (%v); it must be read-only", src, err)
	}

	// Re-running is a no-op (everything already present), and idempotent.
	out, err = run(t, 2*time.Minute, s.skrog, "migrate", "--from-desktop",
		"--only", probeImg, "--only", probeVol, "--state-dir", s.stateDir,
		"--docker", s.docker, "--docker-host", dockerHost)
	must(t, out, err, "skrog migrate (second run)")
	if !strings.Contains(out, "Nothing to migrate") {
		t.Errorf("second migrate should be a no-op, got:\n%s", out)
	}
}

func stageInterrupt(t *testing.T, s *state) {
	// The #35 shape: kill a client mid-request, then prove the bridge still
	// answers AND that nothing leaked. Under the v0.1 socat relay this stage
	// could only assert responsiveness (the leak was bounded by an idle
	// timeout, not fixed); with the vsock agent (#40) both ends of the
	// transport are owned, a killed client's connection tears down
	// explicitly, and the wsl.exe count must return to its pre-interrupt
	// value — the regression #35 asked for.
	before := wslProcCount(t)

	long := exec.Command(s.docker, "run", "--rm", "alpine:latest", "sleep", "30")
	long.Env = s.dockerEnv()
	if err := long.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
	long.Process.Kill()
	long.Wait()

	out, err := dockerE(t, s, time.Minute, "version", "--format", "{{.Server.Version}}")
	must(t, out, err, "engine after an interrupted client")
	if out == "" {
		t.Error("engine did not answer after a client was killed mid-run")
	}

	// Teardown is not instantaneous; give it a moment, but far less than the
	// 5-minute socat idle timeout that used to be the only backstop.
	deadline := time.Now().Add(30 * time.Second)
	after := wslProcCount(t)
	for after > before && time.Now().Before(deadline) {
		time.Sleep(2 * time.Second)
		after = wslProcCount(t)
	}
	if after > before {
		t.Errorf("wsl.exe count %d did not return to the pre-interrupt %d; the interrupted client leaked its relay", after, before)
	}
}

func stageVsockServed(t *testing.T, s *state) {
	// The suite installed from the published release, so this asserts the
	// shipping artifact chain end to end: the rootfs carries skrog-agent, and
	// the proxy's vsock dialer reached it over a suite's worth of traffic.
	logBytes, err := os.ReadFile(filepath.Join(s.stateDir, "proxy-e2e.log"))
	if err != nil {
		t.Fatalf("reading proxy log: %v", err)
	}
	if bad := unexpectedFallback(string(logBytes)); bad != "" {
		t.Errorf("proxy degraded to the socat fallback; the published rootfs should carry a reachable skrog-agent: %s", bad)
	}
}

// unexpectedFallback returns why a proxy log shows more use of the socat
// fallback than an engine start explains, or "".
//
// The fallback logs a line when it is first used and another on recovery. A
// connection made while the engine is starting can find the agent not up yet
// and fall back, by design (run 51183107398). That is fine if the fast path
// comes back; a fallback at any other time, or one never recovered from, is
// not.
func unexpectedFallback(log string) string {
	starting, degraded := false, ""
	for _, line := range strings.Split(log, "\n") {
		switch {
		case strings.Contains(line, "engine is down; starting it"):
			starting = true
		case strings.Contains(line, `msg="engine recovered"`):
			starting = false
		case strings.Contains(line, "using fallback transport"):
			if !starting {
				return "not during an engine start: " + strings.TrimSpace(line)
			}
			degraded = strings.TrimSpace(line)
		case strings.Contains(line, "recovered to the fast path"):
			degraded = ""
		}
	}
	if degraded != "" {
		return "never recovered: " + degraded
	}
	return ""
}

func stageUninstall(t *testing.T, s *state) {
	// The proxy must not outlive the engine it serves.
	if s.proxy != nil && s.proxy.Process != nil {
		s.proxy.Process.Kill()
		s.proxy.Wait()
	}
	if s.proxyLog != nil {
		s.proxyLog.Close()
	}
	keepLogs(s)

	out, err := run(t, 5*time.Minute, s.skrog, "uninstall", "--state-dir", s.stateDir, "--distro", distro, "--yes")
	must(t, out, err, "skrog uninstall")
	s.uninstalled = true
}

func stageClean(t *testing.T, s *state) {
	out, _ := run(t, 30*time.Second, "wsl.exe", "--list", "--quiet")
	if strings.Contains(strings.ReplaceAll(out, "\x00", ""), distro) {
		t.Errorf("distro %q still registered after uninstall", distro)
	}
	if _, err := os.Stat(s.dataDir); !os.IsNotExist(err) {
		t.Errorf("data dir still present: %s", s.dataDir)
	}
	if _, err := os.Stat(filepath.Join(s.stateDir, "manifest.json")); !os.IsNotExist(err) {
		t.Error("install manifest still present after uninstall")
	}

	// The machine's own docker context must be exactly where the suite found
	// it. This is not tidiness: the `skrog` context is one global object
	// shared with any real install, so a suite that took it and did not hand
	// it back left the developer with a broken `docker --context skrog` and
	// no clue why (#217). An empty baseline is just as much of an assertion —
	// a suite that installs and uninstalls must leave no context behind
	// either.
	if after := skrogContextEndpoint(t, s); after != s.skrogCtxBefore {
		t.Errorf("the machine's `skrog` docker context changed: before=%q after=%q\n"+
			"the suite must hand back a context it took from another install",
			s.skrogCtxBefore, after)
	}

	// The bounded #35 leak means "returns to baseline" cannot be asserted yet;
	// what can be is that the suite did not permanently double the population.
	after := wslProcCount(t)
	t.Logf("wsl.exe count: before=%d after=%d", s.wslProcsBefore, after)
	if after > s.wslProcsBefore+3 {
		t.Errorf("wsl.exe count grew from %d to %d; relay processes are leaking beyond the bound",
			s.wslProcsBefore, after)
	}

	// The supervisor must not outlive the install it served (#474).
	//
	// Nothing else here can catch that, and until SupervisorRestart ran the
	// suite was not even exposed to it: the supervisor this asks about is not
	// the one stageProxy started and stageUninstall killed by handle.
	// `restart --supervisor` replaced that one, and the replacement was
	// spawned detached and released by `skrog start` — an orphan with no
	// parent to kill it. That is not an artefact of the suite. It is what a
	// supervisor looks like on every real install, where autostart or
	// skrogw.exe launched it exactly the same way.
	//
	// `skrog status` cannot answer this: it reports a supervisor only for an
	// install it can still find, so after uninstall it says "stopped" however
	// many are running. supervisor.lock is the product's own record, and the
	// file status itself reads — an exclusively-opened DELETE_ON_CLOSE handle
	// (internal/supervise), so it exists while a supervisor holds it and the
	// OS removes it when that process dies.
	lock := filepath.Join(s.stateDir, "supervisor.lock")
	if _, err := os.Stat(lock); err == nil {
		t.Errorf("a supervisor is still running after uninstall: %s is still held.\n"+
			"It serves a pipe into a distro that no longer exists, can re-point the "+
			"`skrog` docker context the uninstall just unwired, and holds skrog.exe open "+
			"so the directory it lives in cannot be deleted", lock)
	}

	// No emulation handler may outlive the install either (#465). These are
	// KERNEL state shared by every distro in the utility VM, so leaving one
	// behind means Skrog changed how an unrelated Ubuntu executes foreign
	// binaries and then removed the thing that could undo it. "Nothing left
	// behind" has to include the kernel.
	//
	// Same bound as in the stop check: a torn-down VM answers "gone" too. The
	// assertion is that it is never still THERE.
	for _, h := range []string{"qemu-aarch64", "qemu-x86_64"} {
		if emulationHandlerPresent(t, h) {
			t.Errorf("binfmt handler %s is still registered after uninstall; "+
				"it is kernel-wide and Skrog is no longer here to remove it", h)
		}
	}
}

func stageDesktopIntact(t *testing.T, s *state) {
	if !s.ddWorkedBefore {
		t.Skip("Docker Desktop was not serving before the suite; nothing to compare against")
	}
	out, err := s.runDocker(t, 2*time.Minute, "--context", "desktop-linux", "run", "--rm", "hello-world")
	if err != nil {
		t.Fatalf("Docker Desktop broken after the suite: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Hello from Docker!") {
		t.Errorf("Docker Desktop output unexpected:\n%s", out)
	}
}

// keptLogsDir is where keepLogs copies the state dir's logs, relative to the
// package directory `go test` runs in. The e2e workflow uploads it.
const keptLogsDir = "state-logs"

// keepLogs copies the logs in the suite's state dir -- supervisor.log and its
// rotations, audit.log, watchdog.log, proxy-e2e.log -- to keptLogsDir before
// uninstall removes the state dir and the test removes its TempDir. Without
// them a failed nightly has only the suite's own output to go on: the three
// "engine did not come up" failures fixed by #530 had nothing else (#556).
//
// Both the Uninstall stage and forceCleanup call it, after stopping the
// supervisor so the files are complete. The second call, after a passing
// run, finds the state dir already gone and keeps the first call's copies.
func keepLogs(s *state) {
	if s.stateDir == "" {
		return
	}
	logs, _ := filepath.Glob(filepath.Join(s.stateDir, "*.log*"))
	if len(logs) == 0 {
		return
	}
	if err := os.MkdirAll(keptLogsDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "keeping logs: %v\n", err)
		return
	}
	for _, src := range logs {
		b, err := os.ReadFile(src)
		if err == nil {
			err = os.WriteFile(filepath.Join(keptLogsDir, filepath.Base(src)), b, 0o644)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "keeping %s: %v\n", filepath.Base(src), err)
		}
	}
}

// forceCleanup removes whatever a failed run left, using the binary itself so
// the cleanup path is also the product's own.
func forceCleanup(s *state) {
	if s.proxy != nil && s.proxy.Process != nil {
		s.proxy.Process.Kill()
		s.proxy.Wait()
	}
	if s.proxyLog != nil {
		s.proxyLog.Close()
	}
	keepLogs(s)

	// Every step is bounded. This runs after a failure, and the failure is
	// often WSL itself wedging: run 49167983931 had `wsl --shutdown` time out,
	// then sat 37 minutes in this function's unbounded `skrog uninstall` until
	// the job's hour ran out. The job then ended without its log or its
	// artifacts, so the one line saying what went wrong was never seen. A
	// cleanup that gives up leaves a runner that is thrown away anyway; on a
	// developer's machine it says what it could not remove.
	cleanup := func(name string, args ...string) {
		if out, err := runBounded(exec.Command(name, args...), cleanupStepTimeout,
			filepath.Base(name)+" "+strings.Join(args, " ")); errors.Is(err, errTimedOut) {
			fmt.Fprintf(os.Stderr, "cleanup: %v\n%s\n", err, out)
		}
	}
	// Always by name: with no manifest in the suite's state dir (an install
	// that failed early, or after the Uninstall stage) a bare uninstall used
	// to fall back to skrog-engine -- the developer's real engine (#610).
	if s.skrog != "" && s.stateDir != "" && !s.uninstalled {
		cleanup(s.skrog, "uninstall", "--state-dir", s.stateDir, "--distro", distro, "--yes")
	}
	cleanup("wsl.exe", "--unregister", distro)
	// The per-workspace engine stageTargets creates (#539), should that stage
	// have died before removing it.
	for _, name := range []string{targetName, prevTargetName} {
		if s.skrog != "" && s.stateDir != "" {
			cleanup(s.skrog, "target", "remove", name, "--state-dir", s.stateDir, "--yes")
		}
		cleanup("wsl.exe", "--unregister", "skrog-"+name)
	}
}

// cleanupStepTimeout bounds each forceCleanup step. An uninstall is under a
// minute on a healthy machine; four steps at this bound still end well inside
// the job's hour.
const cleanupStepTimeout = 3 * time.Minute

// findDocker resolves the docker CLI: PATH first, then where Docker Desktop
// installs it. Test environments (notably Git Bash) often lack the PATH entry
// while the binary is right there.
func findDocker() string {
	if p, err := exec.LookPath("docker"); err == nil {
		return p
	}
	for _, c := range []string{
		filepath.Join(os.Getenv("ProgramFiles"), "Docker", "Docker", "resources", "bin", "docker.exe"),
	} {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return ""
}

// dockerEnv builds the child environment for docker invocations: the suite's
// engine selected, and the CLI's own directory on PATH. The latter matters
// when docker was found outside PATH — its credential helper
// (docker-credential-wincred) lives next to it and is resolved via PATH, and
// without it every pull fails with "error getting credentials". The same fact
// is why #9 bundles the helper alongside the CLI.
func (s *state) dockerEnv() []string {
	env := append(os.Environ(),
		"DOCKER_HOST="+dockerHost,
		"DOCKER_CONTEXT=",
	)
	dir := filepath.Dir(s.docker)
	for i, kv := range env {
		if strings.HasPrefix(strings.ToUpper(kv), "PATH=") {
			env[i] = kv + string(os.PathListSeparator) + dir
			return env
		}
	}
	return append(env, "PATH="+dir)
}

// hostEnv is the environment for docker commands aimed at the machine's own
// engines (Docker Desktop), not the suite's: PATH gains the CLI's directory so
// its credential helper resolves, and no DOCKER_HOST override is applied.
func (s *state) hostEnv() []string {
	env := os.Environ()
	dir := filepath.Dir(s.docker)
	for i, kv := range env {
		if strings.HasPrefix(strings.ToUpper(kv), "PATH=") {
			env[i] = kv + string(os.PathListSeparator) + dir
			return env
		}
	}
	return append(env, "PATH="+dir)
}

// runDocker runs the docker CLI with hostEnv, for Desktop-facing checks.
func (s *state) runDocker(t *testing.T, timeout time.Duration, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(s.docker, args...)
	cmd.Env = s.hostEnv()
	return runBounded(cmd, timeout, "docker")
}

// stageAuditToggle is the regression test for #202: the audit setting has to
// take effect against a supervisor that is ALREADY RUNNING.
//
// The suite could not have caught the original bug, and did not: it turned
// audit on before the first install, so the supervisor read "on" at startup
// and everything downstream worked. The whole defect lived in the transition,
// which nothing exercised — the unit tests passed, and a real
// `docker run --privileged` on a machine that had just been told to deny it
// succeeded. So this stage changes the setting mid-life, both ways, and
// checks the log follows.
func stageAuditToggle(t *testing.T, s *state) {
	logPath := filepath.Join(s.stateDir, "audit.log")
	size := func() int64 {
		t.Helper()
		fi, err := os.Stat(logPath)
		if os.IsNotExist(err) {
			return 0
		}
		if err != nil {
			t.Fatalf("stat audit log: %v", err)
		}
		return fi.Size()
	}
	setAudit := func(v string) {
		t.Helper()
		out, err := run(t, 30*time.Second, s.skrog, "config",
			"--state-dir", s.stateDir, "set", "audit", v)
		must(t, out, err, "skrog config set audit "+v)
	}
	// One container-affecting call, which the log must either gain or ignore.
	touchEngine := func() {
		t.Helper()
		out, err := dockerE(t, s, 2*time.Minute, "run", "--rm", "hello-world")
		must(t, out, err, "docker run hello-world")
	}

	// --- off, mid-life: recording must stop, with no restart ---
	setAudit("off")
	// The switch closes the log on its next observed call, so let one pass
	// before measuring; otherwise this races the transition rather than
	// testing it.
	touchEngine()
	before := size()
	touchEngine()
	if got := size(); got != before {
		t.Errorf("audit log grew from %d to %d after `config set audit off` — "+
			"turning it off did not take effect", before, got)
	}

	// --- on again, mid-life: the original bug ---
	setAudit("on")
	deadline := time.Now().Add(60 * time.Second)
	for {
		touchEngine()
		if size() > before {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("audit log did not grow after `config set audit on` against a "+
				"running supervisor — the setting is not live (#202). log=%s size=%d",
				logPath, size())
		}
		time.Sleep(time.Second)
	}

	// And the new records are real events, not a truncated or corrupted file.
	out, err := run(t, 30*time.Second, s.skrog, "audit", "--state-dir", s.stateDir, "tail", "-n", "5")
	must(t, out, err, "audit tail after re-enabling")
	if !strings.Contains(out, "container-create") {
		t.Errorf("no container-create after re-enabling the audit log:\n%s", out)
	}
}

// stageSupervisorRestart covers `skrog restart --supervisor` (#202): before
// it, the only way to recycle the supervisor was to kill the process by hand,
// which is not a documented action and not something a user should have to
// discover.
func stageSupervisorRestart(t *testing.T, s *state) {
	supervisorRunning := func() bool {
		t.Helper()
		out, err := run(t, 30*time.Second, s.skrog, "status", "--state-dir", s.stateDir, "--json")
		if err != nil {
			return false
		}
		var st struct {
			Supervisor string `json:"supervisor"`
			Engine     string `json:"engine"`
		}
		if jerr := json.Unmarshal([]byte(out), &st); jerr != nil {
			t.Fatalf("status --json unparseable: %v\n%s", jerr, out)
		}
		return st.Supervisor == "running"
	}

	if !supervisorRunning() {
		t.Fatal("no supervisor running before the restart test")
	}

	// Delete the endpoint record first, so that finding one afterwards proves
	// the *replacement* supervisor wrote its own (#273) rather than the old
	// one's happening to survive. The record has to follow the live process:
	// that is the whole reason status reports what was bound instead of asking
	// the selector again.
	endpointFile := filepath.Join(s.stateDir, "endpoint.json")
	if err := os.Remove(endpointFile); err != nil && !os.IsNotExist(err) {
		t.Fatalf("removing the endpoint record before the restart: %v", err)
	}

	out, err := run(t, 5*time.Minute, s.skrog, "restart", "--state-dir", s.stateDir, "--supervisor")
	must(t, out, err, "skrog restart --supervisor")

	if !supervisorRunning() {
		t.Fatal("no supervisor running after `skrog restart --supervisor`")
	}

	status, err := run(t, 30*time.Second, s.skrog, "status", "--state-dir", s.stateDir, "--json")
	must(t, status, err, "skrog status --json after the restart")
	var after struct {
		Endpoint *struct {
			Pipe string `json:"pipe"`
		} `json:"endpoint"`
	}
	if jerr := json.Unmarshal([]byte(status), &after); jerr != nil {
		t.Fatalf("status --json unparseable: %v\n%s", jerr, status)
	}
	switch {
	case after.Endpoint == nil:
		t.Errorf("the replacement supervisor recorded no endpoint:\n%s", status)
	case after.Endpoint.Pipe != pipeName:
		t.Errorf("endpoint.pipe = %q after the restart, want %q", after.Endpoint.Pipe, pipeName)
	}
	// The point of recycling it is that the bridge comes back with it: a
	// supervisor that exited and left no replacement would fail every docker
	// command from here on, which is the failure this must never introduce.
	out, err = dockerE(t, s, 2*time.Minute, "run", "--rm", "hello-world")
	must(t, out, err, "docker run after a supervisor restart")

	// The request file must not survive: a leftover note would shut down the
	// next supervisor on sight.
	if _, err := os.Stat(filepath.Join(s.stateDir, "restart-request")); !os.IsNotExist(err) {
		t.Errorf("restart-request still present after the restart completed (err=%v)", err)
	}
}

// stageUpgradeCheck covers `skrog upgrade` (#191) against a fresh install:
// the engine it just installed is by definition the newest this build can
// reach, so the check must say so and the plan must be empty.
//
// The apply path is exercised by hand against a scratch install at an older
// engine rather than here, because making this stage install an old engine
// first would add minutes to every run for one assertion.
func stageUpgradeCheck(t *testing.T, s *state) {
	out, err := run(t, 2*time.Minute, s.skrog, "upgrade", "--state-dir", s.stateDir, "--json")
	must(t, out, err, "skrog upgrade --json")

	var rep struct {
		Streams []struct {
			Name    string `json:"name"`
			Current string `json:"current"`
			Status  string `json:"status"`
		} `json:"streams"`
		Offline bool `json:"offline"`
	}
	if jerr := json.Unmarshal([]byte(out), &rep); jerr != nil {
		t.Fatalf("upgrade --json unparseable: %v\n%s", jerr, out)
	}

	byName := map[string]string{}
	current := map[string]string{}
	for _, st := range rep.Streams {
		byName[st.Name] = st.Status
		current[st.Name] = st.Current
	}
	for _, want := range []string{"app", "engine", "cli"} {
		if _, ok := byName[want]; !ok {
			t.Errorf("no %q stream in the report: %s", want, out)
		}
	}
	if byName["engine"] != "current" {
		t.Errorf("engine status = %q right after install, want current (installed %q)",
			byName["engine"], current["engine"])
	}

	// --offline must still answer for the engine, because the manifest is
	// compiled in — and must not claim the app is current when it did not look.
	out, err = run(t, 30*time.Second, s.skrog, "upgrade", "--state-dir", s.stateDir, "--offline", "--json")
	must(t, out, err, "skrog upgrade --offline --json")
	if !strings.Contains(out, `"offline": true`) {
		t.Errorf("--offline did not report itself as offline:\n%s", out)
	}
	var off struct {
		Streams []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"streams"`
	}
	if jerr := json.Unmarshal([]byte(out), &off); jerr != nil {
		t.Fatalf("offline report unparseable: %v", jerr)
	}
	for _, st := range off.Streams {
		if st.Name == "app" && st.Status == "current" {
			t.Error("the app reads 'current' offline; a check that did not happen must not read as one that passed")
		}
		if st.Name == "engine" && st.Status != "current" {
			t.Errorf("engine status = %q offline, want current — the manifest is compiled in", st.Status)
		}
	}

	// A dry run on an up-to-date install has nothing to say and must exit 0.
	out, err = run(t, 30*time.Second, s.skrog, "upgrade", "--state-dir", s.stateDir, "--dry-run")
	must(t, out, err, "skrog upgrade --dry-run")
	if strings.Contains(out, "would run:") {
		t.Errorf("a dry run proposed work on a current install:\n%s", out)
	}
}

// stageUpgradeApply drives a real `upgrade --apply` over the running install
// (#629), which nothing exercised until #627 shipped: the app swap stopped the
// supervisor, expected the watchdog to restart it, and the watchdog does not
// restart a requested exit. The command reported success with docker down.
//
// It cannot publish a release, so it serves one. This source is built twice,
// stamped 0.0.1 (the install being upgraded) and 0.0.2 (the "release", zipped
// with a SHA256SUMS), and upgrade.TestSourceEnv points the upgrade at a local
// server holding the second. So the --apply code under test is THIS commit's,
// which is the point: upgrading from a published release would run the
// released code instead.
//
// The old binaries sit in their own directory with skrogw.exe beside them, as
// in a real install, so the restart goes through the watchdog too. The
// suite's supervisor serves a custom pipe, so "keeps a custom pipe" is checked
// by the docker call at the end.
func stageUpgradeApply(t *testing.T, s *state) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	build := func(version, dir string) {
		t.Helper()
		for _, pkg := range []string{"skrog", "skrogw"} {
			cmd := exec.Command("go", "build", "-tags", "upgradetestsource", "-ldflags", "-X main.buildVersion="+version,
				"-o", filepath.Join(dir, pkg+".exe"), "./cmd/"+pkg)
			cmd.Dir = repoRoot
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("building %s %s: %v\n%s", pkg, version, err, out)
			}
		}
	}
	oldDir := filepath.Join(s.workDir, "upgrade-install")
	newDir := filepath.Join(s.workDir, "upgrade-release")
	build("0.0.1", oldDir)
	build("0.0.2", newDir)

	// The release, laid out as GitHub serves it.
	asset := fmt.Sprintf("skrog_0.0.2_windows_%s.zip", runtime.GOARCH)
	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	for _, name := range []string{"skrog.exe", "skrogw.exe"} {
		b, err := os.ReadFile(filepath.Join(newDir, name))
		if err != nil {
			t.Fatal(err)
		}
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write(b)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zipBytes := zbuf.Bytes()
	sum := sha256.Sum256(zipBytes)
	sums := hex.EncodeToString(sum[:]) + "  " + asset + "\n"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `[{"tag_name":"v0.0.2","draft":false,"prerelease":false}]`)
		case "/download/v0.0.2/SHA256SUMS":
			io.WriteString(w, sums)
		case "/download/v0.0.2/" + asset:
			w.Write(zipBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	oldSkrog := filepath.Join(oldDir, "skrog.exe")
	env := append(os.Environ(), "SKROG_UPGRADE_TEST_SOURCE="+srv.URL)
	out, err := runEnv(t, env, 5*time.Minute, oldSkrog, "upgrade", "--apply", "--yes", "--state-dir", s.stateDir)
	must(t, out, err, "skrog upgrade --apply")
	if !strings.Contains(out, "skrog 0.0.2 is installed") {
		t.Errorf("upgrade output does not report the new version:\n%s", out)
	}

	out, err = run(t, 30*time.Second, oldSkrog, "version", "--state-dir", s.stateDir)
	must(t, out, err, "skrog version after the upgrade")
	if !strings.Contains(strings.SplitN(out, "\n", 2)[0], "0.0.2") {
		t.Errorf("%s reports %q after the upgrade, want 0.0.2", oldSkrog, strings.SplitN(out, "\n", 2)[0])
	}

	// What #627 got wrong: the supervisor must be running again, by itself,
	// from the NEW binary, with its watchdog.
	out, err = run(t, 30*time.Second, oldSkrog, "status", "--state-dir", s.stateDir)
	must(t, out, err, "skrog status after the upgrade")
	if !regexp.MustCompile(`(?m)^supervisor\s+running`).MatchString(out) {
		t.Errorf("the supervisor is not running after upgrade --apply (#627):\n%s", out)
	}
	procs := processesIn(t, oldDir)
	if !procs["skrog.exe supervise"] {
		t.Errorf("no supervisor running from %s after the upgrade; processes there: %v", oldDir, procs)
	}
	if !procs["skrogw.exe"] {
		t.Errorf("no watchdog running from %s after the upgrade; processes there: %v", oldDir, procs)
	}

	// And it serves: docker through the suite's custom pipe, which the
	// replacement supervisor had to keep.
	out, err = dockerE(t, s, 2*time.Minute, "version", "--format", "{{.Server.Version}}")
	must(t, out, err, "docker version after the upgrade")
}

// processesIn lists the skrog processes whose executable is in dir, as
// "skrog.exe supervise" for a supervisor and the image name otherwise.
func processesIn(t *testing.T, dir string) map[string]bool {
	t.Helper()
	script := `Get-CimInstance Win32_Process -Filter "Name like 'skrog%'" | ` +
		`ForEach-Object { "$($_.ExecutablePath)|$($_.CommandLine)" }`
	out, err := exec.Command("powershell", "-NoProfile", "-Command", script).CombinedOutput()
	if err != nil {
		t.Logf("listing processes: %v\n%s", err, out)
	}
	// Compared by the last three path elements, not the whole path: the
	// runner's TEMP is an 8.3 short path (C:\Users\RUNNER~1\...) while
	// Windows reports a process's image by its long one, so a full comparison
	// never matched. The suite's TempDir name keeps the tail unique.
	tail := func(p string) string {
		parts := strings.Split(strings.ToLower(filepath.Clean(p)), string(filepath.Separator))
		if len(parts) > 3 {
			parts = parts[len(parts)-3:]
		}
		return strings.Join(parts, `\`)
	}
	want := tail(dir)
	found := map[string]bool{}
	var all []string
	for _, line := range strings.Split(strings.ReplaceAll(string(out), "\r", ""), "\n") {
		exe, cmdline, ok := strings.Cut(line, "|")
		if !ok {
			continue
		}
		all = append(all, exe+" "+cmdline)
		if tail(filepath.Dir(exe)) != want {
			continue
		}
		name := strings.ToLower(filepath.Base(exe))
		if name == "skrog.exe" && strings.Contains(cmdline, " supervise") {
			name = "skrog.exe supervise"
		}
		found[name] = true
	}
	if len(found) == 0 {
		t.Logf("no skrog process runs from %s; all skrog processes:\n%s", dir, strings.Join(all, "\n"))
	}
	return found
}

// skrogContextEndpoint reports where the machine's shared `skrog` docker
// context points, or "" when there is no such context.
//
// Deliberately tolerant: a missing context, a docker CLI that cannot run, and
// an empty answer are all "", because the assertion this feeds is "unchanged",
// and every one of those states compares correctly against itself.
func skrogContextEndpoint(t *testing.T, s *state) string {
	t.Helper()
	out, err := s.runDocker(t, 30*time.Second, "context", "inspect", "skrog",
		"--format", "{{.Endpoints.docker.Host}}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// stageEmulation drives `emulation.platforms` inside a REAL WSL2 utility VM
// (#465).
//
// #462's own CI already proves the mechanism: a foreign-architecture container
// runs out of the real rootfs, on native runners of both architectures. That
// proof is on Linux runners, in a privileged container, on an ordinary kernel.
// Three things it structurally cannot reach, and this stage is all three:
//
//  1. Registration in a WSL2 utility VM, whose kernel already carries
//     WSLInterop and its own mount arrangement.
//  2. Survival across `wsl --shutdown`, which wipes the kernel table. This is
//     the whole reason registration happens on EVERY engine start, and it is
//     the failure that would present as "emulation randomly stops working
//     after a reboot".
//  3. Deregistration, so Skrog does not leave a machine-wide change behind.
//
// The suite emulates whichever architecture the runner is not, so it means the
// same thing on windows-latest and on a future arm64 runner. The direction
// matters less than the mechanism, which is identical either way.
func stageEmulation(t *testing.T, s *state) {
	foreignArch, handler, uname := "arm64", "qemu-aarch64", "aarch64"
	if runtime.GOARCH == "arm64" {
		foreignArch, handler, uname = "amd64", "qemu-x86_64", "x86_64"
	}

	out, err := run(t, 2*time.Minute, s.skrog, "config", "--state-dir", s.stateDir,
		"set", "emulation.platforms", "linux/"+foreignArch)
	must(t, out, err, "config set emulation.platforms")

	// Registration happens at engine start, so a restart is the apply step --
	// as the docs say, and as a user would do it.
	out, err = run(t, 3*time.Minute, s.skrog, "restart", "--state-dir", s.stateDir)
	must(t, out, err, "skrog restart after enabling emulation")

	if !emulationLive(t, s, handler) {
		t.Fatalf("handler %s is not registered after enabling emulation and restarting", handler)
	}

	// The real proof: a foreign binary actually executes. A registered handler
	// pointing at a missing or wrong interpreter looks identical in the table
	// and fails here (#479).
	if got := foreignUname(t, s, "linux/"+foreignArch); !strings.Contains(got, uname) {
		t.Fatalf("uname -m in a linux/%s container = %q, want %s", foreignArch, got, uname)
	}
	t.Logf("a linux/%s container ran on a %s host and reported %s",
		foreignArch, runtime.GOARCH, uname)

	// `wsl --shutdown` wipes binfmt_misc for the whole utility VM. This is the
	// case registration-on-every-start exists for, and nothing tested it.
	//
	// Machine-wide, and deliberately so: there is no narrower way to reproduce
	// what a reboot does to the table. It takes every distro on the runner
	// down with it, which is why this stage sits near the end of the suite.
	if out, err := run(t, 2*time.Minute, "wsl.exe", "--shutdown"); err != nil {
		t.Fatalf("wsl --shutdown: %v\n%s", err, out)
	}
	out, err = run(t, 5*time.Minute, s.skrog, "start", "--state-dir", s.stateDir)
	must(t, out, err, "skrog start after wsl --shutdown")

	if !emulationLive(t, s, handler) {
		t.Fatalf("handler %s did not come back after `wsl --shutdown` and `skrog start`; "+
			"registration is supposed to happen on every engine start", handler)
	}
	if got := foreignUname(t, s, "linux/"+foreignArch); !strings.Contains(got, uname) {
		t.Fatalf("after `wsl --shutdown`, uname -m = %q, want %s", got, uname)
	}
	t.Logf("emulation survived `wsl --shutdown`, which is what registering on every start buys")

	// Deregistration. StopEngine removes the handlers BEFORE terminating the
	// distro, because they are kernel state that outlives it.
	//
	// What this can observe is bounded, and saying so is the point: if the
	// suite's distro is the last one running, the utility VM goes down with it
	// and the table is gone whether or not Skrog removed anything. So this
	// asserts the handler is never still PRESENT, which is the direction that
	// would be a bug -- Skrog having changed how every distro on the machine
	// executes foreign binaries, and then stopped being the thing that could
	// undo it. A second distro, kept running, would make it a stronger
	// claim.
	out, err = run(t, 3*time.Minute, s.skrog, "stop", "--state-dir", s.stateDir)
	must(t, out, err, "skrog stop")
	if emulationHandlerPresent(t, handler) {
		t.Errorf("handler %s is still registered after `skrog stop`; "+
			"Skrog left a machine-wide change behind", handler)
	}

	// Leave the engine running: the stages after this one expect an install
	// that works, and `stop` records a desired state that outlives the stage.
	out, err = run(t, 5*time.Minute, s.skrog, "start", "--state-dir", s.stateDir)
	must(t, out, err, "skrog start after the deregistration check")
}

// foreignUname pulls alpine for platform as its own step, then runs `uname -m`
// in it, once more if the run printed nothing. A first-time pull inside `docker
// run` once exited 0 with the pull's progress and none of the container's
// output (run 49216549728); the rerun passed. Pulling first keeps the pull's
// noise out of the answer, and the retry tells a lost line from a container
// that did not run: two empty runs still fail.
func foreignUname(t *testing.T, s *state, platform string) string {
	t.Helper()
	out, err := dockerE(t, s, 5*time.Minute, "pull", "--platform", platform, "alpine")
	must(t, out, err, "docker pull --platform "+platform)
	for attempt := 1; ; attempt++ {
		out, err = dockerE(t, s, 2*time.Minute, "run", "--rm", "--platform", platform,
			"alpine", "uname", "-m")
		must(t, out, err, "docker run --platform "+platform)
		if got := strings.TrimSpace(out); got != "" || attempt == 2 {
			return got
		}
		t.Logf("docker run --platform %s exited 0 and printed nothing; running it once more", platform)
	}
}

// stageVirtiofsOwnership records what ownership looks like on a bind-mounted
// Windows folder over 9p and then over virtiofs (#641).
//
// Doctor and install recommend virtiofs, and upstream reports that on it
// files show as root:root and chown succeeds without changing anything
// (microsoft/WSL#41991, fix in #41995). Nobody had checked that against
// Skrog's engine. 9p without the metadata option ignores chown too, so the
// comparison needs both transports on the same machine.
//
// It switches through the product's own commands (config set, wsl-config
// apply --yes) and needs `wsl --shutdown` twice, so it runs late, next to
// the other stage that does. ~/.wslconfig is put back as it was.
func stageVirtiofsOwnership(t *testing.T, s *state) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	wslconfig := filepath.Join(home, ".wslconfig")
	orig, readErr := os.ReadFile(wslconfig)
	restart := func(why string) {
		t.Helper()
		if out, err := run(t, 2*time.Minute, "wsl.exe", "--shutdown"); err != nil {
			t.Fatalf("wsl --shutdown (%s): %v\n%s", why, err, out)
		}
		out, err := run(t, 5*time.Minute, s.skrog, "start", "--state-dir", s.stateDir)
		must(t, out, err, "skrog start ("+why+")")
	}
	// The cleanup puts the setting back as it was, not to empty: an install
	// that had chosen a transport must keep it.
	prevOut, err := run(t, 30*time.Second, s.skrog, "config", "--state-dir", s.stateDir, "get", "wsl.virtiofs")
	must(t, prevOut, err, "config get wsl.virtiofs")
	prev := strings.TrimSpace(prevOut)
	t.Cleanup(func() {
		run(t, time.Minute, s.skrog, "config", "--state-dir", s.stateDir, "set", "wsl.virtiofs", prev)
		if readErr == nil {
			os.WriteFile(wslconfig, orig, 0o644)
		} else {
			os.Remove(wslconfig)
		}
		// Back on the machine's own transport for the stages after this one.
		run(t, 2*time.Minute, "wsl.exe", "--shutdown")
		run(t, 5*time.Minute, s.skrog, "start", "--state-dir", s.stateDir)
	})

	before := mountTransport(t, s)
	t.Logf("transport before: %s", before)
	if before != "9p" {
		t.Skipf("the engine mounts Windows drives over %q, not 9p; nothing to compare", before)
	}
	nine := ownershipProbe(t, s, "9p")

	out, err := run(t, time.Minute, s.skrog, "config", "--state-dir", s.stateDir, "set", "wsl.virtiofs", "true")
	must(t, out, err, "config set wsl.virtiofs true")
	out, err = run(t, time.Minute, s.skrog, "wsl-config", "apply", "--yes", "--state-dir", s.stateDir)
	must(t, out, err, "wsl-config apply --yes")
	restart("to pick up virtiofs")

	if got := mountTransport(t, s); got != "virtiofs" {
		t.Fatalf("after wsl.virtiofs true, apply and wsl --shutdown, doctor reads the transport as %q", got)
	}
	vfs := ownershipProbe(t, s, "virtiofs")

	t.Logf("ownership on a bind-mounted Windows folder (#641):\n  9p:       %s\n  virtiofs: %s", nine, vfs)

	// 9p is what most installs run, and its ownership is right: a regression
	// there is Skrog's to fix.
	p := probeFields(nine)
	if p["0"]["after"] != "1234:1234" || p["1000"]["new"] != "1000:1000" || p["1000"]["mode"] != "600" {
		t.Errorf("9p ownership changed: root chown, a non-root user's new file and its chmod "+
			"all used to work on Skrog's bind mounts:\n%s", nine)
	}

	// virtiofs: the upstream bug, measured here on 3.0.5 -- root's chown
	// reports success and changes nothing, a non-root user's new file belongs
	// to root, and so that user cannot chmod it. docs/vm-sizing.md, doctor and
	// the install hint say so. When a WSL release fixes it, this fails, which
	// is the cue to drop those caveats.
	v := probeFields(vfs)
	// A probe that did not run reads as "the bug is present" below, so it
	// would pass the stage while measuring nothing. Each user must report.
	for _, uid := range []string{"0", "1000"} {
		if v[uid]["after"] == "" || v[uid]["new"] == "" {
			t.Fatalf("the virtiofs probe for uid %s reported nothing, so the ownership bug "+
				"cannot be told from a broken probe:\n%s", uid, vfs)
		}
	}
	if v["0"]["after"] == "1234:1234" && v["1000"]["new"] == "1000:1000" {
		t.Errorf("virtiofs ownership now works on this WSL (%s): chown takes and a non-root user owns "+
			"its files. Drop the caveat in docs/vm-sizing.md, doctor's virtiofs check and the "+
			"install hint (#641).\n%s", wslVersion(t), vfs)
	} else {
		t.Logf("virtiofs ownership bug present, as documented (microsoft/WSL#41991)")
	}
}

// probeFields parses ownershipProbe's output into fields per uid.
func probeFields(out string) map[string]map[string]string {
	res := map[string]map[string]string{}
	for _, seg := range strings.Split(out, ";") {
		f := map[string]string{}
		for _, kv := range strings.Fields(seg) {
			if k, v, ok := strings.Cut(kv, "="); ok {
				f[k] = v
			}
		}
		if uid := f["uid"]; uid != "" {
			res[uid] = f
		}
	}
	return res
}

// wslVersion is `wsl --version`'s first line, for a message that names the
// release that changed something.
func wslVersion(t *testing.T) string {
	t.Helper()
	out, _ := run(t, 30*time.Second, "wsl.exe", "--version")
	line, _, _ := strings.Cut(strings.ReplaceAll(out, "\x00", ""), "\n")
	return strings.TrimSpace(line)
}

// mountTransport is doctor's live reading of how Windows drives are mounted.
func mountTransport(t *testing.T, s *state) string {
	t.Helper()
	out, _ := run(t, 2*time.Minute, s.skrog, "doctor", "--state-dir", s.stateDir, "--json")
	var rep struct {
		Results []struct {
			Name    string `json:"name"`
			Summary string `json:"summary"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("doctor --json unparseable: %v\n%s", err, out)
	}
	for _, r := range rep.Results {
		if r.Name == "virtiofs" {
			switch {
			case strings.Contains(r.Summary, "over virtiofs"):
				return "virtiofs"
			case strings.Contains(r.Summary, "over 9p"):
				return "9p"
			}
			return "unknown: " + r.Summary
		}
	}
	return "no virtiofs check"
}

// ownershipProbe bind-mounts a fresh Windows folder and reports, as root and
// as uid 1000: the owner a new file gets, whether chown says it worked, the
// owner afterwards, and whether chmod took.
func ownershipProbe(t *testing.T, s *state, label string) string {
	t.Helper()
	dir := filepath.Join(s.workDir, "ownership-"+label)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const script = `f=/w/$(id -u); touch $f 2>&1; ` +
		`printf 'uid=%s new=%s ' "$(id -u)" "$(stat -c %u:%g $f)"; ` +
		`if chown 1234:1234 $f 2>/dev/null; then printf 'chown=ok '; else printf 'chown=refused '; fi; ` +
		`printf 'after=%s ' "$(stat -c %u:%g $f)"; ` +
		`if echo x >> $f 2>/dev/null; then printf 'append=ok '; else printf 'append=refused '; fi; ` +
		`chmod 600 $f 2>/dev/null; printf 'mode=%s; ' "$(stat -c %a $f)"`
	var parts []string
	for _, user := range []string{"0:0", "1000:1000"} {
		out, err := dockerE(t, s, 3*time.Minute, "run", "--rm", "--user", user,
			"-v", dir+":/w", "alpine", "sh", "-c", script)
		if err != nil {
			parts = append(parts, fmt.Sprintf("[%s failed: %v %s]", user, err, strings.TrimSpace(out)))
			continue
		}
		parts = append(parts, strings.TrimSpace(out))
	}
	return strings.Join(parts, " ")
}

// emulationLive asks the product whether the handler is registered, through
// `skrog doctor --json` rather than by parsing /proc from the test -- doctor
// already reads the table, and going through it means the stage exercises the
// reporting a user would rely on (#480).
func emulationLive(t *testing.T, s *state, handler string) bool {
	t.Helper()
	out, err := run(t, 2*time.Minute, s.skrog, "doctor", "--state-dir", s.stateDir, "--json")
	// doctor exits non-zero when any check fails, which is not this stage's
	// business: the JSON is still emitted and is what is being read.
	if strings.TrimSpace(out) == "" {
		t.Fatalf("doctor --json produced nothing: %v", err)
	}
	var rep struct {
		Results []struct {
			Name    string   `json:"name"`
			Status  string   `json:"status"`
			Summary string   `json:"summary"`
			Detail  []string `json:"detail"`
		} `json:"results"`
	}
	if jerr := json.Unmarshal([]byte(out), &rep); jerr != nil {
		t.Fatalf("doctor --json unparseable: %v\n%s", jerr, out)
	}
	for _, r := range rep.Results {
		switch r.Name {
		case "emulation":
			// The check added in #480: it compares what was asked for against
			// what is live, which is exactly this question.
			if r.Status == "ok" {
				return true
			}
			t.Logf("doctor emulation check: %s — %s", r.Status, r.Summary)
			return false
		case "multi-arch":
			// Fallback for a build without the emulation check: multi-arch
			// names the handlers it found.
			if strings.Contains(r.Summary, handler) {
				return true
			}
		}
	}
	return false
}

// emulationHandlerPresent reads the kernel table directly, which is the only
// way to ask after the engine has been stopped -- doctor skips its emulation
// check when the engine is down, on purpose (#82: doctor never boots a distro
// to answer).
//
// A distro that is not running, or a utility VM that has gone down with it,
// answers "not present", which is the honest reading: there is no table left
// to carry a handler.
func emulationHandlerPresent(t *testing.T, handler string) bool {
	t.Helper()
	out, err := run(t, 2*time.Minute, "wsl.exe", "-d", distro, "-u", "root", "--exec",
		"sh", "-c", "ls /proc/sys/fs/binfmt_misc/ 2>/dev/null || true")
	if err != nil {
		t.Logf("could not read the handler table (distro down, which is itself an answer): %v", err)
		return false
	}
	return strings.Contains(strings.ReplaceAll(out, "\x00", ""), handler)
}

// targetName is the per-workspace engine stageTargets creates. Its distro is
// skrog-<name>, its pipe \.\pipe\skrog-<name>, its context skrog-<name>.
const targetName = "e2e-two"

// prevTargetName is the second engine stageTargets creates, pinned to the
// build's rollback target, so two engine versions run side by side (#639).
const prevTargetName = "e2e-prev"

// stageTargets is #539 end to end, against a real second engine: create it,
// switch to it, prove it is ISOLATED from the engine beside it, and remove it
// without leaving anything behind. The suite's own engine and the machine's
// docker context are put back exactly as they were found.
func stageTargets(t *testing.T, s *state) {
	ctxName := "skrog-" + targetName

	// docker against a named context, with nothing in the environment that would
	// override it (DOCKER_HOST and DOCKER_CONTEXT beat --context).
	dockerCtx := func(timeout time.Duration, args ...string) (string, error) {
		var env []string
		for _, kv := range os.Environ() {
			switch strings.ToUpper(strings.SplitN(kv, "=", 2)[0]) {
			case "DOCKER_HOST", "DOCKER_CONTEXT":
				continue
			}
			env = append(env, kv)
		}
		env = append(env, "PATH="+os.Getenv("PATH")+string(os.PathListSeparator)+filepath.Dir(s.docker))
		return runEnv(t, env, timeout, s.docker, append([]string{"--context", ctxName}, args...)...)
	}

	// Put the machine's current docker context back afterwards, whatever
	// happens: `skrog use` changes it, and a test must not.
	before, _ := runEnv(t, os.Environ(), 30*time.Second, s.docker, "context", "show")
	t.Cleanup(func() {
		if before != "" {
			runEnv(t, os.Environ(), 30*time.Second, s.docker, "context", "use", before)
		}
	})

	out, err := run(t, 15*time.Minute, s.skrog, "target", "--state-dir", s.stateDir, "--headless", "create", targetName)
	must(t, out, err, "skrog target create")

	// Listed, stopped (a created engine costs nothing until it is used), and
	// holding disk.
	out, err = run(t, time.Minute, s.skrog, "target", "--state-dir", s.stateDir, "--json", "list")
	must(t, out, err, "skrog target list --json")
	var list struct {
		Targets []struct {
			Name      string `json:"name"`
			Kind      string `json:"kind"`
			State     string `json:"state"`
			DiskBytes int64  `json:"diskBytes"`
		} `json:"targets"`
		TotalDiskBytes int64 `json:"totalDiskBytes"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatalf("target list --json is not JSON: %v\n%s", err, out)
	}
	found := false
	for _, e := range list.Targets {
		if e.Name == targetName {
			found = true
			if e.Kind != "engine" || e.State != "stopped" || e.DiskBytes <= 0 {
				t.Errorf("new engine listed as %+v, want kind engine, stopped, with disk", e)
			}
		}
	}
	if !found {
		t.Fatalf("target list does not show %q:\n%s", targetName, out)
	}
	if list.TotalDiskBytes <= 0 {
		t.Errorf("totalDiskBytes = %d", list.TotalDiskBytes)
	}

	// Switching starts it, and docker through its context reaches ITS dockerd.
	out, err = run(t, 5*time.Minute, s.skrog, "use", "--state-dir", s.stateDir, targetName)
	must(t, out, err, "skrog use")
	if v, err := dockerCtx(time.Minute, "version", "--format", "{{.Server.Version}}"); err != nil || v == "" {
		t.Fatalf("docker through %s did not reach the new engine: %v\n%s", ctxName, err, v)
	}
	if cur, _ := runEnv(t, os.Environ(), 30*time.Second, s.docker, "context", "show"); cur != ctxName {
		t.Errorf("docker context after `skrog use` = %q, want %q", cur, ctxName)
	}

	// The point of the feature: what the suite's own engine pulled is not here.
	// HelloWorld ran earlier, so hello-world is an image there and must not be one here.
	if img, err := dockerE(t, s, time.Minute, "image", "ls", "-q", "hello-world"); err != nil || img == "" {
		t.Fatalf("the suite's own engine lost hello-world: %v %q", err, img)
	}
	if img, err := dockerCtx(time.Minute, "image", "ls", "-q", "hello-world"); err != nil || img != "" {
		t.Errorf("the new engine can see the other engine's image: %v %q", err, img)
	}

	// And the suite's own engine is untouched by all of it.
	if v, err := dockerE(t, s, 30*time.Second, "version", "--format", "{{.Server.Version}}"); err != nil || v == "" {
		t.Errorf("the suite's engine stopped answering: %v %s", err, v)
	}

	// Two engines on different pinned versions, side by side (#639): a second
	// target at the build's rollback target, and `skrog use` moving what plain
	// docker reports between them.
	stageTwoVersions(t, s)

	out, err = run(t, 5*time.Minute, s.skrog, "target", "--state-dir", s.stateDir, "--yes", "remove", targetName)
	must(t, out, err, "skrog target remove")

	// Nothing left behind: no distro, no context, no directory, no listing.
	list2, _ := run(t, 30*time.Second, "wsl.exe", "--list", "--quiet")
	if strings.Contains(strings.ReplaceAll(list2, "\x00", ""), "skrog-"+targetName) {
		t.Errorf("distro skrog-%s still registered after remove:\n%s", targetName, list2)
	}
	if ctxs, _ := runEnv(t, os.Environ(), 30*time.Second, s.docker, "context", "ls", "--format", "{{.Name}}"); strings.Contains(ctxs, ctxName) {
		t.Errorf("docker context %s survived remove:\n%s", ctxName, ctxs)
	}
	if _, err := os.Stat(filepath.Join(s.stateDir, "engines", targetName)); err == nil {
		t.Errorf("engine directory survived remove")
	}
}

// stageTwoVersions runs inside stageTargets, while targetName exists on the
// build's default engine. It creates prevTargetName at the previous published
// engine version, switches between the two with `skrog use`, checks plain
// docker (no --context) follows each switch, then removes the second engine.
func stageTwoVersions(t *testing.T, s *state) {
	t.Helper()
	// Plain docker: whatever the current context is, with nothing in the
	// environment overriding it.
	dockerCurrent := func(args ...string) (string, error) {
		var env []string
		for _, kv := range os.Environ() {
			switch strings.ToUpper(strings.SplitN(kv, "=", 2)[0]) {
			case "DOCKER_HOST", "DOCKER_CONTEXT":
				continue
			}
			env = append(env, kv)
		}
		env = append(env, "PATH="+os.Getenv("PATH")+string(os.PathListSeparator)+filepath.Dir(s.docker))
		return runEnv(t, env, time.Minute, s.docker, args...)
	}
	serverVersion := func() string {
		v, err := dockerCurrent("version", "--format", "{{.Server.Version}}")
		if err != nil {
			t.Fatalf("docker version through the current context: %v\n%s", err, v)
		}
		return strings.TrimSpace(v)
	}

	// The default and the version before it, from the build's own manifest:
	// nothing here is hardcoded, so a version bump needs no test change.
	out, err := run(t, time.Minute, s.skrog, "engine", "list", "--state-dir", s.stateDir, "--json")
	must(t, out, err, "skrog engine list --json")
	var list struct {
		Available []struct {
			Version   string `json:"version"`
			Default   bool   `json:"default"`
			Published bool   `json:"published"`
		} `json:"available"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatalf("engine list --json is not JSON: %v\n%s", err, out)
	}
	def, prev := "", ""
	for _, e := range list.Available {
		switch {
		case e.Default:
			def = e.Version
		case prev == "" && e.Published && def != "" && e.Version != def:
			prev = e.Version
		}
	}
	if def == "" || prev == "" {
		t.Fatalf("engine list offers no default and older published version to pin:\n%s", out)
	}
	t.Logf("default engine %s, previous %s", def, prev)

	out, err = run(t, 15*time.Minute, s.skrog, "target", "--state-dir", s.stateDir, "--headless", "create", prevTargetName, "--engine-version", prev)
	must(t, out, err, "skrog target create --engine-version "+prev)

	// `skrog use` decides what plain docker talks to, in both directions.
	for _, step := range []struct{ name, want string }{
		{prevTargetName, prev},
		{targetName, def},
		{prevTargetName, prev},
	} {
		out, err = run(t, 5*time.Minute, s.skrog, "use", "--state-dir", s.stateDir, step.name)
		must(t, out, err, "skrog use "+step.name)
		if got := serverVersion(); got != step.want {
			t.Errorf("after `skrog use %s`, docker reports engine %s, want %s", step.name, got, step.want)
		}
	}

	// The list agrees: each target at its own version.
	out, err = run(t, time.Minute, s.skrog, "target", "--state-dir", s.stateDir, "--json", "list")
	must(t, out, err, "skrog target list --json")
	var tl struct {
		Targets []struct {
			Name          string `json:"name"`
			EngineVersion string `json:"engineVersion"`
		} `json:"targets"`
	}
	if err := json.Unmarshal([]byte(out), &tl); err != nil {
		t.Fatalf("target list --json is not JSON: %v\n%s", err, out)
	}
	seen := map[string]string{}
	for _, e := range tl.Targets {
		seen[e.Name] = e.EngineVersion
	}
	if seen[targetName] != def || seen[prevTargetName] != prev {
		t.Errorf("target list versions = %v, want %s=%s and %s=%s", seen, targetName, def, prevTargetName, prev)
	}

	// Remove the current one. Its context goes with it, so switch back first
	// the way a user would, then remove.
	out, err = run(t, 5*time.Minute, s.skrog, "use", "--state-dir", s.stateDir, targetName)
	must(t, out, err, "skrog use "+targetName)
	out, err = run(t, 5*time.Minute, s.skrog, "target", "--state-dir", s.stateDir, "--yes", "remove", prevTargetName)
	must(t, out, err, "skrog target remove "+prevTargetName)
	if wl, _ := run(t, 30*time.Second, "wsl.exe", "--list", "--quiet"); strings.Contains(strings.ReplaceAll(wl, "\x00", ""), "skrog-"+prevTargetName) {
		t.Errorf("distro skrog-%s still registered after remove:\n%s", prevTargetName, wl)
	}
	if ctxs, _ := runEnv(t, os.Environ(), 30*time.Second, s.docker, "context", "ls", "--format", "{{.Name}}"); strings.Contains(ctxs, "skrog-"+prevTargetName) {
		t.Errorf("docker context skrog-%s survived remove:\n%s", prevTargetName, ctxs)
	}
	if got := serverVersion(); got != def {
		t.Errorf("after removing %s, docker reports engine %s, want %s", prevTargetName, got, def)
	}
}
