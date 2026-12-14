// Package wslconfig edits the sizing keys in ~/.wslconfig with consent (#148).
//
// A runner VM with 8 GB should not let the engine take four of them, and WSL2's
// sizing lives in ~/.wslconfig -- which is **global**: every WSL2 distro on the
// machine shares it, Docker Desktop's and Rancher's included. So nothing here
// writes without being asked to, and `skrog wsl-config apply` shows the exact
// diff first. It is the same consent shape doctor already uses for the VPN
// remedies (#63), for the same reason.
//
// Three properties matter and are what the tests pin:
//
//   - Nothing else in the file moves. Unknown sections, unknown keys, comments,
//     blank lines and even key order survive a write, because a file this
//     global belongs to the user and not to us.
//   - Applying twice changes nothing (the headless `--yes` path has to be
//     idempotent, or a converge run rewrites a file every time).
//   - A restart is REPORTED, never performed. Sizing takes effect when the WSL
//     VM next starts, and the only way to force that is `wsl --shutdown`, which
//     stops every distro on the machine -- someone else's containers included.
//     Skrog stops its own distro and nothing else, ever.
package wslconfig

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Section is where a managed key lives unless SectionOf says otherwise.
const Section = "wsl2"

// SectionExperimental holds the keys WSL has not promoted to [wsl2].
const SectionExperimental = "experimental"

// SectionOf is the section WSL reads a managed key from.
//
// autoMemoryReclaim is `experimental.autoMemoryReclaim` in WSL's own config
// table, with no `wsl2.` alias (networkingMode has both). Written under [wsl2]
// it is an "Unknown key" WSL ignores, which is what every Skrog release before
// #550 did.
func SectionOf(key string) string {
	if strings.EqualFold(key, KeyAutoMemoryReclaim) {
		return SectionExperimental
	}
	return Section
}

// staleSection is where an older copy of a key may sit that the line Skrog
// writes supersedes, or "" when there is none. Plan removes such a line
// rather than leaving two copies that disagree.
//
//   - autoMemoryReclaim: earlier Skrog releases wrote it under [wsl2], where
//     WSL ignores it (#550).
//   - the networking keys: before WSL 2.0.9 they were [experimental] keys,
//     and files edited by hand then still carry them there. Skrog writes them
//     under [wsl2] (only on 2.0.9 or later), so an old copy left behind can
//     only contradict the new line.
func staleSection(key string) string {
	switch {
	case strings.EqualFold(key, KeyAutoMemoryReclaim):
		return Section
	case strings.EqualFold(key, KeyNetworkingMode),
		strings.EqualFold(key, KeyDNSTunneling),
		strings.EqualFold(key, KeyAutoProxy):
		return SectionExperimental
	}
	return ""
}

// staleWhy says, in the diff, why a stale copy goes.
func staleWhy(section string) string {
	if section == SectionExperimental {
		return "the pre-2.0.9 place; the [wsl2] line replaces it"
	}
	return "where WSL ignores it"
}

// Keys are the settings Skrog manages, in the order a diff shows them.
const (
	KeyMemory            = "memory"
	KeyProcessors        = "processors"
	KeySwap              = "swap"
	KeyAutoMemoryReclaim = "autoMemoryReclaim"
	// KeyVirtiofs switches how WSL2 mounts Windows drives into every distro:
	// virtiofs instead of 9p for /mnt/c (#327). Present from WSL 2.9.x.
	//
	// It belongs here rather than in doctor's advice, next to the networking
	// keys, because it is the same KIND of setting as memory and processors:
	// machine-wide, deliberate, and about how the VM performs rather than how
	// it reaches the network. Measured on WSL 3.1.0, a Windows folder
	// bind-mounted into a container reads about 3x faster, writes about 2x
	// faster, and handles many small files 2-3x faster (docs/vm-sizing.md).
	KeyVirtiofs = "virtiofs"

	// The networking keys (#540). Written only as the preset NetworkingPreset
	// returns, never one by one: they change how every distro on the machine
	// reaches the network, and the combination is what was measured.
	KeyNetworkingMode = "networkingMode"
	KeyDNSTunneling   = "dnsTunneling"
	KeyAutoProxy      = "autoProxy"
)

// Managed lists them in display order. Deliberately short: these are the knobs
// a runner owner sets deliberately. Nothing writes any of them unasked,
// install included; `skrog wsl-config apply` shows the diff and asks.
func Managed() []string {
	return []string{KeyMemory, KeyProcessors, KeySwap, KeyAutoMemoryReclaim, KeyVirtiofs,
		KeyNetworkingMode, KeyDNSTunneling, KeyAutoProxy}
}

// The values of Skrog's wsl.networking-mode setting.
const (
	NetworkingMirrored = "mirrored"
	NetworkingNAT      = "nat"
)

// NetworkingPreset is what wsl.networking-mode writes (#540).
//
// mirrored is the fix docs/vpn.md has long told people to type by hand: the
// distro shares Windows' interfaces, so it gets the VPN's routes; DNS is
// answered by Windows (dnsTunneling), which is what split-DNS VPNs need; and
// the distro inherits Windows' proxy settings (autoProxy). nat puts the mode
// back and leaves the other two alone, since both also work under NAT.
func NetworkingPreset(mode string) map[string]string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case NetworkingMirrored:
		return map[string]string{
			KeyNetworkingMode: NetworkingMirrored,
			KeyDNSTunneling:   "true",
			KeyAutoProxy:      "true",
		}
	case NetworkingNAT:
		return map[string]string{KeyNetworkingMode: NetworkingNAT}
	}
	return nil
}

// MinBuildMirrored is the first Windows build with mirrored networking and
// DNS tunnelling: Windows 11 22H2. On Windows 10, WSL warns that the mode is
// unsupported and falls back to NAT, so writing it there buys nothing.
const MinBuildMirrored = 22621

// MinWSLNetworking is the WSL release that reads dnsTunneling and autoProxy
// under [wsl2]. Before it they were [experimental] keys, and under [wsl2]
// they would be ignored.
const MinWSLNetworking = "2.0.9"

// CheckNetworking says why the preset for mode cannot take effect on this
// machine, or nil when it can. nat is always allowed: it is WSL's default.
// An unknown WSL version is not refused, since the CLI reports none on some
// in-box builds that are long past 2.0.9.
func CheckNetworking(mode string, windowsBuild uint32, wslVersion string) error {
	if !strings.EqualFold(strings.TrimSpace(mode), NetworkingMirrored) {
		return nil
	}
	if windowsBuild != 0 && windowsBuild < MinBuildMirrored {
		return fmt.Errorf("mirrored networking needs Windows 11 22H2 or later (build %d); this is build %d, where WSL ignores it and stays on NAT",
			MinBuildMirrored, windowsBuild)
	}
	if wslVersion != "" && versionBefore(wslVersion, MinWSLNetworking) {
		return fmt.Errorf("mirrored networking with dnsTunneling and autoProxy needs WSL %s or later; this is %s (`wsl --update`)",
			MinWSLNetworking, wslVersion)
	}
	return nil
}

// versionBefore compares dotted numeric versions; a part that does not parse
// counts as 0.
func versionBefore(v, min string) bool {
	a, b := strings.Split(v, "."), strings.Split(min, ".")
	for i := 0; i < len(a) || i < len(b); i++ {
		var x, y int
		if i < len(a) {
			x, _ = strconv.Atoi(a[i])
		}
		if i < len(b) {
			y, _ = strconv.Atoi(b[i])
		}
		if x != y {
			return x < y
		}
	}
	return false
}

// Path is ~/.wslconfig.
func Path() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("locating the home directory: %w", err)
	}
	return filepath.Join(home, ".wslconfig"), nil
}

// File is a parsed ~/.wslconfig that remembers its own layout.
type File struct {
	// lines is the file verbatim, so a write can put back everything it did
	// not deliberately change.
	lines []string
	// path is where it came from; empty for a file that does not exist yet.
	path string
	// existed records whether there was a file at all, which changes the
	// wording of a diff ("create" versus "edit").
	existed bool
}

// Load reads ~/.wslconfig. A missing file is an empty one, not an error: a
// machine that has never been tuned is the common case.
func Load(path string) (*File, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return &File{path: path}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	f := &File{path: path, existed: true}
	text := strings.ReplaceAll(string(b), "\r\n", "\n")
	f.lines = strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	return f, nil
}

// Existed reports whether the file was there before.
func (f *File) Existed() bool { return f.existed }

// Get returns a key's current value in the section WSL reads it from, and
// whether it was set there. A copy in any other section is not reported: WSL
// ignores it, so it is not the effective value.
func (f *File) Get(key string) (string, bool) {
	i := f.find(key)
	if i < 0 {
		return "", false
	}
	_, v := splitKV(f.lines[i])
	return v, true
}

// GetIn returns a key from a named section, for settings Skrog reports but
// does not manage (#613): `[experimental] memoryPageSize`, `[general]
// instanceIdleTimeout`. Same matching as Get: only that section counts.
func (f *File) GetIn(section, key string) (string, bool) {
	i := f.findIn(section, key)
	if i < 0 {
		return "", false
	}
	_, v := splitKV(f.lines[i])
	return v, true
}

// All returns every managed key currently set, for reporting the effective
// configuration.
func (f *File) All() map[string]string {
	out := map[string]string{}
	for _, k := range Managed() {
		if v, ok := f.Get(k); ok {
			out[k] = v
		}
	}
	return out
}

// find locates a key inside the section WSL reads it from, or -1.
func (f *File) find(key string) int {
	return f.findIn(SectionOf(key), key)
}

// findIn locates a key inside the named section, or -1. Comparison is
// case-insensitive on both the section and the key, because WSL is.
func (f *File) findIn(section, key string) int {
	inSection := false
	for i, line := range f.lines {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
			inSection = strings.EqualFold(strings.Trim(t, "[]"), section)
			continue
		}
		if !inSection || t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, ";") {
			continue
		}
		if k, _ := splitKV(line); strings.EqualFold(k, key) {
			return i
		}
	}
	return -1
}

func splitKV(line string) (key, value string) {
	eq := strings.IndexByte(line, '=')
	if eq < 0 {
		return strings.TrimSpace(line), ""
	}
	return strings.TrimSpace(line[:eq]), strings.TrimSpace(line[eq+1:])
}

// Change is one line a write would alter.
type Change struct {
	Key string
	// Old is the current value; empty with Added means the key was absent.
	Old string
	New string
	// Added is true when the key is not in the file yet.
	Added bool
	// StaleSection names the section a dead copy of the key is removed from
	// (an earlier Skrog wrote it where WSL does not read it); empty otherwise.
	StaleSection string
	// Stale is the value on that dead line.
	Stale string
}

// String renders a change as a diff line, which is what consent is given to.
// A key outside [wsl2] names its section, and a moved line says why, because
// "- x / + x" with the same value would otherwise read as a no-op.
func (c Change) String() string {
	where := ""
	if s := SectionOf(c.Key); s != Section {
		where = "  (under [" + s + "])"
	}
	var b strings.Builder
	if c.StaleSection != "" {
		fmt.Fprintf(&b, "- %s=%s  (under [%s], %s)\n", c.Key, c.Stale, c.StaleSection, staleWhy(c.StaleSection))
	}
	if c.Added {
		fmt.Fprintf(&b, "+ %s=%s%s", c.Key, c.New, where)
		return b.String()
	}
	if strings.EqualFold(c.Old, c.New) {
		// Only the dead copy goes; the live line is already right.
		return strings.TrimSuffix(b.String(), "\n")
	}
	fmt.Fprintf(&b, "- %s=%s%s\n+ %s=%s%s", c.Key, c.Old, where, c.Key, c.New, where)
	return b.String()
}

// Plan returns the changes needed to make the managed keys in the file match
// desired, and nothing else. A key whose value already matches produces no
// change, which is what makes `apply --yes` idempotent.
func (f *File) Plan(desired map[string]string) []Change {
	var out []Change
	for _, k := range Managed() {
		want, ok := desired[k]
		if !ok || strings.TrimSpace(want) == "" {
			continue // unset in Skrog's config: not ours to touch
		}
		cur, present := f.Get(k)
		c := Change{Key: k, Old: cur, New: want, Added: !present}
		if s := staleSection(k); s != "" {
			if i := f.findIn(s, k); i >= 0 {
				c.StaleSection = s
				_, c.Stale = splitKV(f.lines[i])
			}
		}
		if present && strings.EqualFold(cur, want) && c.StaleSection == "" {
			continue
		}
		out = append(out, c)
	}
	return out
}

// Apply writes the changes, preserving everything else in the file byte for
// byte apart from the lines it edits. The write is atomic: a crash mid-write
// must not leave a global config file truncated.
func (f *File) Apply(changes []Change) error {
	if len(changes) == 0 {
		return nil
	}
	for _, c := range changes {
		if c.StaleSection != "" {
			if i := f.findIn(c.StaleSection, c.Key); i >= 0 {
				f.lines = append(f.lines[:i], f.lines[i+1:]...)
			}
		}
		if i := f.find(c.Key); i >= 0 {
			// Keep any inline comment: someone wrote it for a reason.
			f.lines[i] = c.Key + "=" + c.New + inlineComment(f.lines[i])
			continue
		}
		f.insertIntoSection(SectionOf(c.Key), c.Key+"="+c.New)
	}
	return f.write()
}

// inlineComment returns the trailing "  # ..." of a line, if any.
func inlineComment(line string) string {
	if i := strings.IndexAny(line, "#;"); i >= 0 {
		return "  " + strings.TrimSpace(line[i:])
	}
	return ""
}

// insertIntoSection appends a line at the end of the named section, creating
// the section when the file has none. Appending rather than sorting keeps the
// user's own ordering intact.
func (f *File) insertIntoSection(section, line string) {
	start := -1
	end := len(f.lines)
	for i, l := range f.lines {
		t := strings.TrimSpace(l)
		if !strings.HasPrefix(t, "[") || !strings.HasSuffix(t, "]") {
			continue
		}
		if strings.EqualFold(strings.Trim(t, "[]"), section) {
			start = i
			end = len(f.lines)
			continue
		}
		if start >= 0 && i > start {
			end = i
			break
		}
	}
	if start < 0 {
		// No such section at all: add one, separated from whatever precedes it.
		if len(f.lines) > 0 && strings.TrimSpace(f.lines[len(f.lines)-1]) != "" {
			f.lines = append(f.lines, "")
		}
		f.lines = append(f.lines, "["+section+"]", line)
		return
	}
	// Insert after the section's last non-blank line, so a trailing blank line
	// stays trailing.
	insert := end
	for insert > start+1 && strings.TrimSpace(f.lines[insert-1]) == "" {
		insert--
	}
	rest := append([]string{line}, f.lines[insert:]...)
	f.lines = append(f.lines[:insert], rest...)
}

func (f *File) write() error {
	content := strings.Join(f.lines, "\r\n") + "\r\n"
	dir := filepath.Dir(f.path)
	tmp, err := os.CreateTemp(dir, ".wslconfig-*")
	if err != nil {
		return fmt.Errorf("writing %s: %w", f.path, err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.WriteString(content); err != nil {
		tmp.Close()
		return fmt.Errorf("writing %s: %w", f.path, err)
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, f.path); err != nil {
		return fmt.Errorf("replacing %s: %w", f.path, err)
	}
	f.existed = true
	return nil
}

// Validate checks one managed key's value the way WSL would read it, so a typo
// fails at `skrog config set` rather than silently making the VM's sizing
// something other than what was asked for.
func Validate(key, value string) (string, error) {
	v := strings.TrimSpace(value)
	if v == "" {
		return "", nil // clearing is always allowed
	}
	switch key {
	case KeyMemory, KeySwap:
		return validateSizeValue(key, v)
	case KeyProcessors:
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return "", fmt.Errorf("%s: %q is not a positive whole number of CPUs", key, value)
		}
		return strconv.Itoa(n), nil
	case KeyAutoMemoryReclaim:
		switch strings.ToLower(v) {
		case "gradual", "dropcache", "disabled":
			return strings.ToLower(v), nil
		}
		return "", fmt.Errorf("%s: %q is not gradual, dropcache or disabled", key, value)
	case KeyNetworkingMode:
		switch strings.ToLower(v) {
		case NetworkingMirrored, NetworkingNAT:
			return strings.ToLower(v), nil
		}
		return "", fmt.Errorf("%q is not mirrored or nat", value)
	case KeyVirtiofs, KeyDNSTunneling, KeyAutoProxy:
		switch strings.ToLower(v) {
		case "true", "false":
			return strings.ToLower(v), nil
		}
		return "", fmt.Errorf("%s: %q is not true or false", key, value)
	}
	return "", fmt.Errorf("%q is not a managed .wslconfig key (managed: %s)",
		key, strings.Join(Managed(), ", "))
}

// validateSizeValue accepts WSL's size syntax: a number with an optional
// MB/GB suffix. `swap=0` is meaningful (no swap file at all), so zero is
// allowed here where it is not for processors.
func validateSizeValue(key, v string) (string, error) {
	up := strings.ToUpper(v)
	num := strings.TrimRight(up, "BKMGT")
	unit := strings.TrimPrefix(up, num)
	f, err := strconv.ParseFloat(num, 64)
	if err != nil || f < 0 {
		return "", fmt.Errorf("%s: %q is not a size like 4GB, 512MB or 0", key, v)
	}
	switch unit {
	case "", "B":
		if f == 0 {
			return "0", nil
		}
		// A bare number in .wslconfig is bytes, which is almost never what
		// someone means when they type 4.
		return "", fmt.Errorf("%s: %q has no unit; write %sGB or %sMB", key, v, num, num)
	case "KB", "MB", "GB", "TB":
		return strings.TrimSuffix(num, ".0") + unit, nil
	}
	return "", fmt.Errorf("%s: %q is not a size like 4GB, 512MB or 0", key, v)
}

// Bytes parses a managed size value into bytes, for reporting and for the
// small-host warning. Returns 0 for an unset or unparseable value.
func Bytes(v string) uint64 {
	up := strings.ToUpper(strings.TrimSpace(v))
	if up == "" {
		return 0
	}
	num := strings.TrimRight(up, "BKMGT")
	unit := strings.TrimPrefix(up, num)
	f, err := strconv.ParseFloat(num, 64)
	if err != nil || f < 0 {
		return 0
	}
	mult := map[string]float64{"": 1, "B": 1, "KB": 1 << 10, "MB": 1 << 20, "GB": 1 << 30, "TB": 1 << 40}[unit]
	if mult == 0 {
		return 0
	}
	return uint64(f * mult)
}

// SortedKeys is a small helper for stable reporting.
func SortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// KeepsDistrosAlive reports whether a `[general] instanceIdleTimeout` value
// stops WSL from ever idle-terminating a distro (#613). The WSL settings
// app's "Keep WSL VM alive" option writes -1; WSL treats any negative value
// the same way. Once every distro has stopped, the VM still goes idle on
// vmIdleTimeout as usual.
func KeepsDistrosAlive(instanceIdleTimeout string) bool {
	v, err := strconv.Atoi(strings.TrimSpace(instanceIdleTimeout))
	return err == nil && v < 0
}

// InstanceIdleTimeout reads `[general] instanceIdleTimeout` from the global
// ~/.wslconfig, or "" when it is not set or the file cannot be read.
func InstanceIdleTimeout() string {
	p, err := Path()
	if err != nil {
		return ""
	}
	f, err := Load(p)
	if err != nil {
		return ""
	}
	v, _ := f.GetIn("general", "instanceIdleTimeout")
	return v
}
