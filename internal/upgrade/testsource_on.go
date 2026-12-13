//go:build upgradetestsource

package upgrade

// testSourceBuild: this build honours TestSourceEnv. Set only by the
// acceptance suite's own builds (go build -tags upgradetestsource).
const testSourceBuild = true
