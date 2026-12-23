package integrate

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestUsesReadsTheEnginesAnswer(t *testing.T) {
	mt, f, _ := gatedUbuntu(t)
	f.out = map[string]string{"sh": "wsl: a notice\n" +
		"skrog-use:" + MountsDir + "/Ubuntu mounted container web\n" +
		"skrog-use:" + MountsDir + "/Debian missing volume data\n" +
		"skrog-use:" + MountsDir + "/.. missing container odd\n"}
	got, err := mt.Manager.Uses(context.Background(), "skrog-engine")
	want := []Use{
		{Distro: "Ubuntu", Kind: "container", Name: "web", Mounted: true, Gated: true},
		{Distro: "Debian", Kind: "volume", Name: "data"},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Uses = %+v, %v\nwant   %+v", got, err, want)
	}
}

// The script against a scratch tree shaped like the engine's.
func TestUsesScriptNamesContainersAndVolumes(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := filepath.ToSlash(t.TempDir())
	for p, body := range map[string]string{
		"/containers/a/hostconfig.json": `{"Binds":["` + MountsDir + `/Ubuntu/home/me:/t","` + MountsDir + `/Ubuntu/srv:/s"]}`,
		"/containers/a/config.v2.json":  `{"Config":{"Image":"x"},"Name":"/web","MountPoints":{"/t":{"Name":"","Source":"/y"}}}`,
		"/containers/b/hostconfig.json": `{"Binds":["/mnt/c/x:/x"]}`,
		"/containers/b/config.v2.json":  `{"Name":"/other"}`,
		"/volumes/data/opts.json":       `{"MountDevice":"` + MountsDir + `/Debian/srv"}`,
	} {
		os.MkdirAll(filepath.Dir(dir+p), 0o755)
		if err := os.WriteFile(dir+p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, err := exec.Command(sh, "-c", strings.ReplaceAll(usesScript, "/var/lib/docker", dir)).CombinedOutput()
	want := "skrog-use:" + MountsDir + "/Ubuntu missing container web\nskrog-use:" + MountsDir + "/Debian missing volume data"
	if err != nil || strings.TrimSpace(string(out)) != want {
		t.Errorf("script printed %q (%v)\nwant %q", out, err, want)
	}
}
