package redact

import (
	"strings"
	"testing"
)

// Made-up tokens, assembled at run time so secret scanners don't take the
// source for a leaked credential. Only the shape matters to the redactor.
var (
	fakeGitHub = "ghp" + "_aB3dE5fG7hI9jK1lM3nO5pQ7rS9tU1vW3xY5"
	fakeGitLab = "glpat" + "-x8Yz2Ab4Cd6Ef8Gh0Ij2"
	fakeDocker = "dckr" + "_pat_2b3e4f5a6b7c8d9e0f1a2b3c4d5"
)

// The values below are shaped like the real thing and are not real: the AWS
// one is AWS's own documented example, the rest are made up.
func TestRedactorMasksRealShapedSecrets(t *testing.T) {
	cases := []struct {
		name, in string
		gone     []string // must not survive
		kept     []string // must survive
	}{
		{"proxy URL user and password",
			`HTTPS_PROXY=http://jdoe:S3cr3t!pw@proxy.corp.example:8080`,
			[]string{"jdoe", "S3cr3t!pw"}, []string{"http://****@proxy.corp.example:8080"}},
		{"proxy URL token only",
			`"proxy": "https://ab12cd34ef@proxy.example"`,
			[]string{"ab12cd34ef"}, []string{"https://****@proxy.example"}},
		{"an @ in the path is not a credential",
			`fetching https://registry.example/v2/library/alpine/manifests/sha256@abc`,
			nil, []string{"registry.example/v2/library/alpine/manifests/sha256@abc"}},
		{"GitHub token in a log line",
			`level=ERROR msg="pull failed" token=` + fakeGitHub,
			[]string{fakeGitHub}, []string{`msg="pull failed"`}},
		{"GitHub token without a key",
			"using " + fakeGitHub + " for the download",
			[]string{fakeGitHub}, []string{"for the download"}},
		{"GitLab token",
			"CI_JOB_TOKEN " + fakeGitLab,
			[]string{fakeGitLab}, nil},
		{"AWS access key",
			`AWS_ACCESS_KEY_ID=AKIAIOSFODNN7EXAMPLE`,
			[]string{"AKIAIOSFODNN7EXAMPLE"}, []string{"AWS_ACCESS_KEY_ID="}},
		{"AWS secret in an env dump",
			`AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY`,
			[]string{"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"}, []string{"AWS_SECRET_ACCESS_KEY="}},
		{"Docker Hub PAT",
			fakeDocker,
			[]string{fakeDocker}, nil},
		{"bearer header",
			`Authorization: Bearer abcDEF123456.ghiJKL789`,
			[]string{"abcDEF123456.ghiJKL789"}, []string{"Bearer ****"}},
		{"basic header",
			`Authorization: Basic dXNlcjpwYXNzd29yZA==`,
			[]string{"dXNlcjpwYXNzd29yZA=="}, nil},
		{"JWT",
			`id_token eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U`,
			[]string{"eyJhbGciOiJIUzI1NiJ9"}, nil},
		{"JSON secret field",
			`{"registryPassword": "hunter2-but-longer", "user": "builder"}`,
			[]string{"hunter2-but-longer"}, []string{`"registryPassword": "****"`, `"user": "builder"`}},
		{"JSON auth blob as in config.json",
			`{"auths":{"registry.example":{"auth":"dXNlcjpwYXNz"}}}`,
			[]string{"dXNlcjpwYXNz"}, nil},
		{"command-line flag",
			`dockerd --tlskey-password=opensesame --debug`,
			[]string{"opensesame"}, []string{"--debug"}},
		{"private key block",
			"before\n-----BEGIN EC PRIVATE KEY-----\nMHcCAQEEIBkg4LVWM9nuwNSk3yByxZpYRTBnVJk5oVxgplvsdvyNoAoGCCqGSM49\n-----END EC PRIVATE KEY-----\nafter",
			[]string{"MHcCAQEEIBkg4LVWM9nuwNSk3yByxZpYRTBnVJk5oVxgplvsdvyNoAoGCCqGSM49"}, []string{"before", "after", "[private key removed]"}},
		{"harmless secret-named fields stay",
			`credentials: ok  auth: true  password=`,
			nil, []string{"credentials: ok", "auth: true"}},
		{"user name in a Windows path",
			`state dir C:\Users\jdoe\AppData\Local\skrog`,
			[]string{"jdoe"}, []string{`C:\Users\****\AppData\Local\skrog`}},
		{"user name in a JSON-escaped path",
			`{"stateDir":"C:\\Users\\jdoe\\AppData\\Local\\skrog"}`,
			[]string{"jdoe"}, []string{`C:\\Users\\****\\AppData`}},
		{"user name in a WSL mount path",
			`bind /mnt/c/Users/jdoe/src:/src`,
			[]string{"jdoe"}, []string{"/mnt/c/Users/****/src"}},
		{"user name on its own",
			`owner JDOE (S-1-5-21-1)`,
			[]string{"JDOE"}, []string{"S-1-5-21-1"}},
		{"shared profiles are not users",
			`C:\Users\Public\Documents`,
			nil, []string{`C:\Users\Public\Documents`}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := &Redactor{UserName: "jdoe"}
			got := r.String(c.in)
			for _, g := range c.gone {
				if strings.Contains(got, g) {
					t.Errorf("%q survived:\n in: %s\nout: %s", g, c.in, got)
				}
			}
			for _, k := range c.kept {
				if !strings.Contains(got, k) {
					t.Errorf("%q is missing:\n in: %s\nout: %s", k, c.in, got)
				}
			}
		})
	}
}

func TestKeepPathsLeavesTheUserNameButNotSecrets(t *testing.T) {
	r := &Redactor{UserName: "jdoe", KeepPaths: true}
	got := r.String(`C:\Users\jdoe\x http://jdoe:pw12345@proxy`)
	if !strings.Contains(got, `C:\Users\jdoe\x`) {
		t.Errorf("--keep-paths masked the path: %s", got)
	}
	if strings.Contains(got, "pw12345") {
		t.Errorf("--keep-paths let a proxy password through: %s", got)
	}
}

func TestCountsWhatItMasked(t *testing.T) {
	r := &Redactor{UserName: "jdoe"}
	r.String(`http://a:b@h C:\Users\jdoe token=abcdefgh123`)
	got := strings.Join(r.Counts(), "\n")
	for _, want := range []string{KindURLCredentials + ": 1", KindUserName + ": 1", KindSecretField + ": 1"} {
		if !strings.Contains(got, want) {
			t.Errorf("counts missing %q:\n%s", want, got)
		}
	}
}
