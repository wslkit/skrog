//go:build !windows

package policy

// RegistryPath is where Group Policy puts Skrog's machine settings on Windows.
const RegistryPath = `Software\Policies\Skrog`

func readRegistryConfig() (ConfigLayer, error) { return ConfigLayer{}, nil }

// RegistrySource names the registry layer in messages.
func RegistrySource() string { return `HKLM\` + RegistryPath }

// RegistryStamp is "" where there is no registry.
func RegistryStamp() string { return "" }
