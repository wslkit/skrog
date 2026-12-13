package doctor

// checkVirtiofs reports how the engine distro mounts Windows drives.
//
// It used to warn on 9p, on the reasoning that every `docker run -v
// ${PWD}:/app` goes through this mount and the warning could be retired for
// good by switching. Measured on docs/vm-sizing.md's hardware, virtiofs reads
// 4.0x faster, lists 3.1x faster and deletes 1.7x faster; writes are a wash.
//
// Then #641 measured ownership through Skrog's engine. On virtiofs a
// container running as a non-root user creates files in a bind mount that
// belong to root, mode 644, so it cannot write them. That is most dev
// containers. Until WSL fixes it (microsoft/WSL#41991), 9p is OK, and the
// check names virtiofs as an option for root-only workloads instead of
// recommending it. The e2e stage VirtiofsOwnershipRecorded fails once a WSL
// release fixes ownership; that is the time to reconsider warning.
//
// The verdict comes from /proc/mounts, not from ~/.wslconfig, because the two
// disagree exactly when someone would ask. See provision.MountTransport.
func checkVirtiofs() Check {
	c := Check{Name: "virtiofs", Title: "Windows drive mounts"}
	c.Run = func(f Facts) Result {
		switch f.MountTransport {
		case "":
			// Either the engine is down, or the grep found nothing. Both mean
			// "not measured", and doctor does not boot a distro to answer
			// (#82). Guessing from the config file here would be worse than
			// silence: it is the guess that is wrong in the interesting cases.
			return result(c, Skip, "engine not running, so the live mount was not read")

		case "virtiofs":
			r := result(c, OK, "Windows drives are mounted over virtiofs")
			r.Detail = []string{
				"  the faster transport, and confirmed live rather than inferred from",
				"  ~/.wslconfig -- WSL below 2.9 ignores the key silently, and it needs a",
				"  `wsl --shutdown` to take effect.",
				"",
				virtiofsOwnershipNote[0],
				virtiofsOwnershipNote[1],
				virtiofsOwnershipNote[2],
			}
			return r
		}

		// OK, not a warning (#641). virtiofs is faster, but on it a non-root
		// container cannot write files it creates in a bind mount, which is
		// most dev containers. Until WSL fixes that, 9p is the right default
		// and recommending the switch would be wrong advice for many people.
		r := result(c, OK, "Windows drives are mounted over 9p, which keeps file ownership right")
		r.Detail = []string{
			"  virtiofs reads faster (measured on WSL 2.9.11, docs/vm-sizing.md):",
			"    read 256 MB        205 MB/s -> 811 MB/s   4.0x",
			"    ls -l 1000 files       0.68 s -> 0.22 s   3.1x",
			"    delete 1000 files      1.52 s -> 0.92 s   1.7x",
			"    writes                              a wash",
			virtiofsOwnershipNote[0],
			virtiofsOwnershipNote[1],
			virtiofsOwnershipNote[2],
			"  If every container you bind-mount into runs as root, you can switch",
			"  (machine-wide: ~/.wslconfig is shared by every WSL2 distro, and the",
			"  shutdown stops everything, Docker Desktop included):",
			"    skrog config set wsl.virtiofs true",
			"    skrog wsl-config apply",
			"    wsl --shutdown",
		}
		return r
	}
	return c
}

// virtiofsOwnershipNote is the ownership caveat (#641), measured through
// Skrog's engine on WSL 3.0.5: on virtiofs, a non-root container user's new
// files belong to root, mode 644, so it cannot write or chmod them, and chown
// reports success without changing anything. The e2e stage
// VirtiofsOwnershipRecorded fails once a WSL release fixes it; drop this then.
var virtiofsOwnershipNote = [3]string{
	"  Ownership is not right yet (microsoft/WSL#41991): a container",
	"  running as a non-root user creates files owned by root that it then cannot",
	"  write or chmod, and chown changes nothing. 9p gets this right (docs/vm-sizing.md).",
}
