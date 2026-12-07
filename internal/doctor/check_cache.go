package doctor

// checkCache reports on the registry cache (#576). It is quiet unless the
// cache is enabled. When it is, the failure worth a warning is the silent
// one: dockerd cannot reach the mirror, falls back to the upstream on every
// pull, and nothing fails -- the cache is simply bypassed and the rate limit
// it exists for is back. A warning rather than a failure for that reason:
// pulls still work.
func checkCache() Check {
	c := Check{Name: "cache", Title: "Registry cache"}
	c.Run = func(f Facts) Result {
		st := f.Cache
		if st == nil {
			return result(c, Skip, "not checked (engine not running)")
		}
		if !st.Enabled {
			return result(c, Skip, "registry cache is off")
		}
		if !st.Running {
			r := result(c, Warn, "the registry cache container is stopped")
			r.Remedy = "run `docker start skrog-cache`, or `skrog cache enable` to recreate it."
			return r
		}
		if !st.Wired {
			r := result(c, Warn, "the registry cache is running but the engine is not using it")
			r.Detail = []string{"  daemon.json has no registry-mirrors entry for " + st.MirrorURL}
			r.Remedy = "run `skrog cache enable` to rewire it."
			return r
		}
		if !st.ReachChecked {
			return result(c, OK, "registry cache running at "+st.MirrorURL+" (reachability not checked)")
		}
		if !st.Reachable {
			r := result(c, Warn, "the engine cannot reach the registry cache; pulls bypass it")
			r.Detail = []string{
				"  " + st.MirrorURL + ": " + st.ReachError,
				"  dockerd falls back to the upstream, so pulls work but are not cached",
			}
			r.Remedy = "try `skrog restart`; if it persists, see `docker logs skrog-cache` " +
				"and `skrog logs --source dockerd`."
			return r
		}
		return result(c, OK, "registry cache running and reachable at "+st.MirrorURL)
	}
	return c
}
