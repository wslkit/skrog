package doctor

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// checkDistroFiles finds containers and volumes that use a WSL distro's files
// (#656) while the engine cannot see them.
//
// Skrog makes such a container fail to start rather than run on an empty
// folder, but the error is runc's "not a directory: Are you trying to mount a
// directory onto a file", which names neither the cause nor the fix. The usual
// cause is `skrog wsl-integrate --remove` with containers still using the
// distro.
func checkDistroFiles() Check {
	c := Check{Name: "distro-files", Title: "containers using a WSL distro's files"}
	c.Run = func(f Facts) Result {
		if !f.DistroFilesRead {
			return result(c, Skip, "engine not running, or it could not be asked")
		}
		if len(f.DistroFiles) == 0 {
			return result(c, Skip, "no container or volume uses a WSL distro's files")
		}
		users := map[string][]string{}
		gated := map[string]bool{}
		for _, u := range f.DistroFiles {
			if !u.Mounted {
				users[u.Distro] = append(users[u.Distro], u.Kind+" "+u.Name)
				gated[u.Distro] = u.Gated
			}
		}
		if len(users) == 0 {
			return result(c, OK, fmt.Sprintf("visible to the engine for all %d that use them", len(f.DistroFiles)))
		}

		distros := make([]string, 0, len(users))
		for d := range users {
			distros = append(distros, d)
		}
		sort.Strings(distros)
		r := result(c, Warn, "the engine cannot see the files of "+strings.Join(distros, ", ")+
			", so containers using them do not start")
		var remedies []string
		for _, d := range distros {
			why := "integrated, but its files could not be made visible"
			remedy := fmt.Sprintf("check that `wsl -d %s` starts, then `skrog restart`; `skrog logs` says why if it still fails", d)
			switch {
			case len(f.WSLDistros) > 0 && !slices.Contains(f.WSLDistros, d):
				why = "no longer installed"
				remedy = fmt.Sprintf("%s is gone: remove what used it, or recreate it on other files", d)
			case !gated[d]:
				why = "not integrated, or only with --raw-socket"
				remedy = fmt.Sprintf("`skrog wsl-integrate %s`, then `skrog restart`; or remove what used it", d)
			}
			r.Detail = append(r.Detail, fmt.Sprintf("  %s (%s): %s", d, why, strings.Join(users[d], ", ")))
			remedies = append(remedies, remedy)
		}
		r.Detail = append(r.Detail, `  docker reports this as "not a directory" when such a container starts.`)
		r.Remedy = strings.Join(remedies, "\n") + "\n(`skrog restart` stops running containers)"
		return r
	}
	return c
}
