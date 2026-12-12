package doctor

import (
	"strings"
	"testing"

	"github.com/wslkit/skrog/internal/supervise"
	"github.com/wslkit/skrog/internal/version"
)

func TestCheckSupervisor(t *testing.T) {
	installed := version.Report{Engine: version.EngineInfo{Installed: true}}
	base := func(mut func(*Facts)) Facts {
		f := Facts{Report: report(installed), Desired: string(supervise.DesiredRunning)}
		mut(&f)
		return f
	}

	cases := []struct {
		name string
		f    Facts
		want Status
	}{
		{"not installed", Facts{Report: report(version.Report{})}, Skip},
		{"held and reachable", base(func(f *Facts) { f.SupervisorHeld = true; f.EngineReachable = true }), OK},
		{"held and idle", base(func(f *Facts) { f.SupervisorHeld = true; f.EngineIdle = true }), OK},
		{"held but unreachable", base(func(f *Facts) { f.SupervisorHeld = true }), Fail},
		{"reachable but not held", base(func(f *Facts) { f.EngineReachable = true }), Warn},
		{"neither", base(func(f *Facts) {}), Warn},
		{"stopped by request, held", base(func(f *Facts) { f.Desired = string(supervise.DesiredStopped); f.SupervisorHeld = true }), OK},
		{"stopped by request, not held", base(func(f *Facts) { f.Desired = string(supervise.DesiredStopped) }), OK},
		// #609: failing to start outranks "idle" -- it used to read as OK with
		// "a docker command wakes it" while every wake failed.
		{"held, idle, failing to start", base(func(f *Facts) {
			f.SupervisorHeld = true
			f.EngineIdle = true
			f.StartFailure = &supervise.StartFailure{Error: "x", Code: "Wsl/Service/CreateInstance/CreateVm/HCS/ERROR_LOGON_TYPE_NOT_GRANTED", Attempts: 2}
		}), Fail},
		{"reachable, stale failure record", base(func(f *Facts) {
			f.SupervisorHeld = true
			f.EngineReachable = true
			f.StartFailure = &supervise.StartFailure{Error: "x", Attempts: 1}
		}), OK},
	}
	c := checkSupervisor()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := c.Run(tc.f).Status; got != tc.want {
				t.Fatalf("status = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCheckSupervisorNamesTheWSLErrorAndRemedy(t *testing.T) {
	f := Facts{
		Report:         report(version.Report{Engine: version.EngineInfo{Installed: true}}),
		Desired:        string(supervise.DesiredRunning),
		SupervisorHeld: true,
		EngineIdle:     true,
		StartFailure: &supervise.StartFailure{
			Error:    "dockerd did not create /var/run/docker.sock within 1m0s. Last log lines:\nLogon failure",
			Code:     "Wsl/Service/CreateInstance/CreateVm/HCS/ERROR_LOGON_TYPE_NOT_GRANTED",
			Attempts: 3,
		},
	}
	r := checkSupervisor().Run(f)
	if r.Status != Fail {
		t.Fatalf("status = %v, want Fail", r.Status)
	}
	all := r.Summary + "\n" + strings.Join(r.Detail, "\n") + "\n" + r.Remedy
	for _, want := range []string{"3 attempt", "ERROR_LOGON_TYPE_NOT_GRANTED", "vmcompute"} {
		if !strings.Contains(all, want) {
			t.Errorf("result does not mention %q:\n%s", want, all)
		}
	}
	if strings.Contains(strings.Join(r.Detail, "\n"), "Logon failure") {
		t.Error("the multi-line error was not cut to its first line")
	}
}
