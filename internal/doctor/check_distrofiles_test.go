package doctor

import (
	"strings"
	"testing"

	"github.com/wslkit/skrog/internal/integrate"
)

func TestDistroFiles(t *testing.T) {
	use := func(distro, name string, mounted, gated bool) integrate.Use {
		return integrate.Use{Distro: distro, Kind: "container", Name: name, Mounted: mounted, Gated: gated}
	}
	installed := []string{"Ubuntu", "skrog-engine"}
	for name, c := range map[string]struct {
		uses    []integrate.Use
		unread  bool
		distros []string
		status  Status
		want    []string // in the summary, detail or remedy
	}{
		"engine down":          {unread: true, status: Skip},
		"none":                 {status: Skip},
		"visible":              {uses: []integrate.Use{use("Ubuntu", "web", true, true)}, status: OK},
		"unwired":              {uses: []integrate.Use{use("Ubuntu", "web", false, false), use("Ubuntu", "db", false, false)}, distros: installed, status: Warn, want: []string{"container web, container db", "`skrog wsl-integrate Ubuntu`"}},
		"integrated, not seen": {uses: []integrate.Use{use("Ubuntu", "web", false, true)}, distros: installed, status: Warn, want: []string{"`wsl -d Ubuntu`"}},
		"distro gone":          {uses: []integrate.Use{use("Debian", "web", false, true)}, distros: installed, status: Warn, want: []string{"no longer installed", "Debian is gone"}},
		"distros not listed":   {uses: []integrate.Use{use("Ubuntu", "web", false, false)}, status: Warn, want: []string{"wsl-integrate Ubuntu"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := checkDistroFiles().Run(Facts{DistroFiles: c.uses, DistroFilesRead: !c.unread, WSLDistros: c.distros})
			if r.Status != c.status {
				t.Fatalf("status = %s (%s), want %s", r.Status, r.Summary, c.status)
			}
			all := r.Summary + "\n" + strings.Join(r.Detail, "\n") + "\n" + r.Remedy
			for _, w := range c.want {
				if !strings.Contains(all, w) {
					t.Errorf("missing %q in:\n%s", w, all)
				}
			}
		})
	}
}
