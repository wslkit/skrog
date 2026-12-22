package pipeproxy

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

// A connection relayed from an integrated WSL distro (#656) starts with a
// one-line preamble naming that distro, sent by `skrog.exe pipe-relay
// --from-distro`:
//
//	\x00skrog-origin/1 distro=<name>\n
//
// The NUL is the marker. An HTTP client's first byte is a method letter, so a
// docker CLI on Windows can never send it by accident, and a connection that
// does not start with it is relayed exactly as before.
//
// The claim is not authenticated, and does not need to be. Only the user's
// own processes can open the pipe, and the same user owns every distro the
// claim could name. Nothing the origin decides grants access: it says where a
// path was written, and every policy rule still judges the request.
const originMagic = "\x00skrog-origin/1 "

// maxOriginLine bounds the preamble. A distro name is short; a longer line
// is not a preamble, and reading on would let a client make the server
// buffer arbitrarily before relaying anything.
const maxOriginLine = 128

// OriginPreamble is what pipe-relay sends first for a connection from distro.
func OriginPreamble(distro string) ([]byte, error) {
	if !ValidDistroName(distro) {
		return nil, fmt.Errorf("%q is not a WSL distro name", distro)
	}
	return []byte(originMagic + "distro=" + distro + "\n"), nil
}

// ValidDistroName reports whether s can be a WSL distro name: letters,
// digits, '.', '_' and '-', as `wsl --import` accepts. Anything else is
// refused rather than escaped, since the name later becomes part of a path.
func ValidDistroName(s string) bool {
	if s == "" || len(s) > 64 || s == "." || s == ".." {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// originConn is a client connection read through the buffer that looked for
// the preamble, carrying the distro it named.
type originConn struct {
	net.Conn
	r      *bufio.Reader
	distro string
	// root answers where the distro's root is visible to the engine, for
	// rewriting its bind sources (#656). Nil when the server has no
	// DistroRoot, and for a connection from Windows.
	root func() (string, error)
	// resolve follows symlinks in the distro's own paths; nil like root.
	resolve func([]string) ([]string, error)
}

func (c *originConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// Origin is the WSL distro the connection was relayed from, or "".
func (c *originConn) Origin() string { return c.distro }

// CloseWrite forwards a half-close; see countingConn.CloseWrite for why an
// embedding wrapper has to spell it out.
func (c *originConn) CloseWrite() error {
	if hc, ok := c.Conn.(halfCloser); ok {
		return hc.CloseWrite()
	}
	return nil
}

type originer interface{ Origin() string }

// OriginOf returns the distro a connection was relayed from, or "" for one
// that came straight from Windows.
func OriginOf(c any) string {
	if o, ok := c.(originer); ok {
		return o.Origin()
	}
	return ""
}

// errBadOrigin marks a preamble that is malformed: the connection is closed
// rather than relayed with a guess.
var errBadOrigin = errors.New("malformed origin preamble")

// readOrigin looks for the preamble and returns the connection to relay,
// which reads through the same buffer so nothing the client sent is lost.
//
// The peek blocks until the client's first byte, with no deadline of its
// own: the handler would block on the request just the same, and a timed-out
// bufio.Reader keeps its error and hands it to the next Read, which would
// fail a slow but healthy client.
func readOrigin(c net.Conn) (net.Conn, error) {
	br := bufio.NewReaderSize(c, 4096)
	oc := &originConn{Conn: c, r: br}
	first, err := br.Peek(1)
	if err != nil || first[0] != 0 {
		return oc, nil
	}
	line, err := br.ReadSlice('\n')
	if err != nil || len(line) > maxOriginLine {
		return nil, errBadOrigin
	}
	rest, ok := strings.CutPrefix(strings.TrimSuffix(string(line), "\n"), originMagic)
	if !ok {
		return nil, errBadOrigin
	}
	distro, ok := strings.CutPrefix(rest, "distro=")
	if !ok || !ValidDistroName(distro) {
		return nil, errBadOrigin
	}
	oc.distro = distro
	return oc, nil
}

// OriginAuditSink is an AuditSink that can also record which WSL distro a
// request came from. The audit log implements it; a sink that does not is
// told nothing about origins.
type OriginAuditSink interface {
	AuditSink
	ObserveFrom(origin string, start time.Time, method, path, rawQuery string, status int, err error)
}

// originAudit stamps one connection's origin on everything it observes.
type originAudit struct {
	inner  OriginAuditSink
	origin string
}

func (a originAudit) Observe(start time.Time, method, path, rawQuery string, status int, err error) {
	a.inner.ObserveFrom(a.origin, start, method, path, rawQuery, status, err)
}

// withOrigin returns sink, stamping client's origin on its records when there
// is one and the sink can carry it.
func withOrigin(sink AuditSink, client net.Conn) AuditSink {
	origin := OriginOf(client)
	if origin == "" {
		return sink
	}
	if os, ok := sink.(OriginAuditSink); ok {
		return originAudit{inner: os, origin: origin}
	}
	return sink
}
