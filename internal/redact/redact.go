// Package redact removes secrets and the Windows user name from diagnostic
// text before it leaves the machine (#658).
//
// Everything `skrog doctor --bundle` and `skrog doctor --report` write goes
// through a Redactor, because both end up attached to public issues. Docker
// Desktop shipped CVE-2026-114409 for exactly this: tokens in a diagnostics
// bundle.
//
// The rules are deliberately greedy. A masked value that turns out to be
// harmless costs a maintainer a question; a token that slips through costs the
// user a credential.
package redact

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// Mask replaces every redacted value.
const Mask = "****"

// Kinds of redaction, as the manifest counts them.
const (
	KindURLCredentials = "URL credentials"
	KindPrivateKey     = "private keys"
	KindToken          = "token-shaped values"
	KindSecretField    = "values of secret-named fields"
	KindUserName       = "Windows user names in paths"
)

var (
	// scheme://user:pass@host and scheme://token@host. The user part stops at
	// the characters that end a URL's authority, so a later @ in the path is
	// left alone. It runs to the last @ before those, because a password can
	// hold an unescaped @.
	urlCredRe = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.\-]*://)[^/\s"'<>]+@`)

	// scheme://user:pa/ss@host: a password with an unescaped slash. A port and
	// a path with an @ look the same (host:5000/app@sha256:...), so a password
	// that starts like a port, digits and then a slash, is taken for one.
	urlSlashCredRe = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.\-]*://)[^/\s:@"'<>]*:([^\s@"'<>]+)@`)
	portPathRe     = regexp.MustCompile(`^[0-9]{1,5}/`)

	// The signature in a pre-signed URL, which is the credential: Azure SAS,
	// S3, Google Cloud Storage, CloudFront. \u0026 is & as Go's JSON writes it.
	urlSignatureRe = regexp.MustCompile(`(?i)((?:[?&;]|\\u0026)(?:sig|signature|x-amz-signature|x-goog-signature)=)[^&\s"'<>\\]+`)

	privateKeyRe = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	// A key cut off by a log tail or a length limit. Without the END line
	// nothing says where the key stops, so the rest of the text goes with it.
	// Without the BEGIN line, the base64 lines above END are the key.
	privateKeyNoEndRe   = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*`)
	privateKeyNoBeginRe = regexp.MustCompile(`(?:[A-Za-z0-9+/=]+(?:\r?\n|\\r|\\n)+)*-----END [A-Z0-9 ]*PRIVATE KEY-----`)

	// Values whose shape gives them away, wherever they appear.
	tokenRes = []*regexp.Regexp{
		regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{30,}\b`),                                  // GitHub tokens
		regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{30,}\b`),                                // GitHub fine-grained
		regexp.MustCompile(`\bglpat-[A-Za-z0-9_\-]{20,}\b`),                                   // GitLab
		regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`),                                   // AWS access key IDs
		regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9\-]{10,}\b`),                              // Slack
		regexp.MustCompile(`\bsk-[A-Za-z0-9_\-]{20,}\b`),                                      // sk- API keys
		regexp.MustCompile(`\bdckr_pat_[A-Za-z0-9_\-]{20,}\b`),                                // Docker Hub
		regexp.MustCompile(`\bnpm_[A-Za-z0-9]{30,}\b`),                                        // npm
		regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}`), // JWTs
	}

	// Authorization: Bearer x / Basic x, in headers and in prose.
	authSchemeRe = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9+/=._\-]{8,}`)

	// An Authorization header, whatever its scheme, to the end of the line or
	// of the quotes it sits in. Digest parameters bring quotes of their own.
	// The scheme is kept: which one was used is often the question.
	authHeaderRe = regexp.MustCompile(`(?i)\b((?:proxy-)?authorization[ \t]*[:=][ \t]*\[?)((?:basic|bearer|negotiate|ntlm|digest|token)[ \t]+)?((?:="[^"\r\n]*"|[^\r\n"'\\\]])+)`)

	// Passwords can hold commas and spaces, which tokens don't. After = the
	// value runs to whitespace, commas included; after a colon, as in YAML, to
	// the end of the line.
	passwordName    = `[A-Za-z0-9_.\-]*(?:password|passwd|passphrase|pwd)[A-Za-z0-9_.\-]*`
	passwordEqRe    = regexp.MustCompile(`(?i)(\b` + passwordName + `[ \t]*=[ \t]*|--` + passwordName + `[= ])([^\s;}"']+)`)
	passwordColonRe = regexp.MustCompile(`(?i)(\b` + passwordName + `[ \t]*:[ \t]*)([^\r\n}"']+)`)

	// A field whose name says it holds a secret: key=value, key: value,
	// "key": "value", and --key value / --key=value on a command line. The
	// value runs to the end of a quoted string or to whitespace, a comma or a
	// closing brace.
	secretName     = `[A-Za-z0-9_.\-]*(?:password|passwd|passphrase|pwd|secret|token|api[_\-]?key|apikey|access[_\-]?key|private[_\-]?key|credentials?|auth)[A-Za-z0-9_.\-]*`
	secretQuotedRe = regexp.MustCompile(`(?i)("` + secretName + `"\s*:\s*")((?:[^"\\]|\\.)*)(")`)
	secretPlainRe  = regexp.MustCompile(`(?i)(\b` + secretName + `\s*[=:]\s*|--` + secretName + `[= ])([^\s,;}"']+|"[^"]*"|'[^']*')`)
)

// Redactor masks secrets and, unless KeepPaths, the Windows user name in paths.
// It counts what it masked, for the manifest. Safe for concurrent use.
type Redactor struct {
	// KeepPaths leaves the user name in paths (`--keep-paths`).
	KeepPaths bool
	// UserName is the Windows user name to mask; empty uses USERNAME and the
	// home directory's last element.
	UserName string

	once   sync.Once
	names  []string
	pathRe *regexp.Regexp

	mu     sync.Mutex
	counts map[string]int
}

func (r *Redactor) init() {
	r.once.Do(func() {
		seen := map[string]bool{}
		add := func(n string) {
			n = strings.TrimSpace(n)
			// Two characters or fewer would mask half the alphabet.
			if len(n) < 3 || seen[strings.ToLower(n)] {
				return
			}
			seen[strings.ToLower(n)] = true
			r.names = append(r.names, n)
		}
		if r.UserName != "" {
			add(r.UserName)
		} else {
			add(os.Getenv("USERNAME"))
			if home, err := os.UserHomeDir(); err == nil {
				add(filepath.Base(home))
			}
		}
		// Any segment after Users\, Users\\ (JSON) or Users/ (/mnt/c/Users,
		// forward-slash Windows paths) is a user name, whoever's it is.
		r.pathRe = regexp.MustCompile(`(?i)(\busers(?:\\\\|\\|/))([^\\/\s"'<>:;|*?]+)`)
	})
}

func (r *Redactor) note(kind string, n int) {
	if n == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.counts == nil {
		r.counts = map[string]int{}
	}
	r.counts[kind] += n
}

// String redacts s.
func (r *Redactor) String(s string) string {
	r.init()

	n := 0
	s = privateKeyRe.ReplaceAllStringFunc(s, func(string) string { n++; return "[private key removed]" })
	s = privateKeyNoEndRe.ReplaceAllStringFunc(s, func(string) string {
		n++
		return "[private key with no END line removed, and everything after it]"
	})
	s = privateKeyNoBeginRe.ReplaceAllStringFunc(s, func(string) string { n++; return "[private key removed]" })
	r.note(KindPrivateKey, n)

	n = 0
	s = urlCredRe.ReplaceAllStringFunc(s, func(m string) string {
		n++
		return urlCredRe.ReplaceAllString(m, "${1}"+Mask+"@")
	})
	s = urlSlashCredRe.ReplaceAllStringFunc(s, func(m string) string {
		sub := urlSlashCredRe.FindStringSubmatch(m)
		if portPathRe.MatchString(sub[2]) {
			return m
		}
		n++
		return sub[1] + Mask + "@"
	})
	s = urlSignatureRe.ReplaceAllStringFunc(s, func(m string) string {
		n++
		return urlSignatureRe.FindStringSubmatch(m)[1] + Mask
	})
	r.note(KindURLCredentials, n)

	n = 0
	for _, re := range tokenRes {
		s = re.ReplaceAllStringFunc(s, func(string) string { n++; return Mask })
	}
	s = authHeaderRe.ReplaceAllStringFunc(s, func(m string) string {
		sub := authHeaderRe.FindStringSubmatch(m)
		if isHarmless(strings.TrimSpace(sub[3])) {
			return m
		}
		n++
		return sub[1] + sub[2] + Mask
	})
	s = authSchemeRe.ReplaceAllStringFunc(s, func(m string) string {
		n++
		return authSchemeRe.ReplaceAllString(m, "${1} "+Mask)
	})
	r.note(KindToken, n)

	n = 0
	s = secretQuotedRe.ReplaceAllStringFunc(s, func(m string) string {
		sub := secretQuotedRe.FindStringSubmatch(m)
		if sub[2] == "" || sub[2] == Mask {
			return m
		}
		n++
		return sub[1] + Mask + sub[3]
	})
	for _, re := range []*regexp.Regexp{passwordEqRe, passwordColonRe} {
		s = re.ReplaceAllStringFunc(s, func(m string) string {
			sub := re.FindStringSubmatch(m)
			// The first word decides, so "password: required by the proxy"
			// stays readable.
			if first := strings.Fields(sub[2]); len(first) == 0 || isHarmless(strings.TrimRight(first[0], ",")) {
				return m
			}
			n++
			return sub[1] + Mask
		})
	}
	s = secretPlainRe.ReplaceAllStringFunc(s, func(m string) string {
		sub := secretPlainRe.FindStringSubmatch(m)
		if isHarmless(sub[2]) {
			return m
		}
		n++
		return sub[1] + Mask
	})
	r.note(KindSecretField, n)

	if !r.KeepPaths {
		n = 0
		s = r.pathRe.ReplaceAllStringFunc(s, func(m string) string {
			sub := r.pathRe.FindStringSubmatch(m)
			switch strings.ToLower(sub[2]) {
			case "public", "default", "default user", "all users", Mask:
				return m
			}
			n++
			return sub[1] + Mask
		})
		for _, name := range r.names {
			re := regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(name) + `\b`)
			s = re.ReplaceAllStringFunc(s, func(string) string { n++; return Mask })
		}
		r.note(KindUserName, n)
	}
	return s
}

// isHarmless is a secret-named field's value that is not a secret: already
// masked, empty, a boolean, or a reference to where the secret lives. "auth:
// true" and "credsStore: desktop" carry no secret; masking them would hide
// what a maintainer needs to see.
func isHarmless(v string) bool {
	v = strings.Trim(v, `"'`)
	switch strings.ToLower(v) {
	case "", Mask, "true", "false", "yes", "no", "on", "off", "none", "null", "<nil>", "set", "unset", "required", "ok",
		// The scheme of an Authorization header; its token is masked on its own.
		"bearer", "basic", "negotiate", "ntlm", "digest", "token":
		return true
	}
	return false
}

// Counts reports how many values of each kind were masked, for the manifest:
// one line per kind, "kind: n", sorted.
func (r *Redactor) Counts() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for k, n := range r.counts {
		out = append(out, fmt.Sprintf("%s: %d", k, n))
	}
	sort.Strings(out)
	return out
}
