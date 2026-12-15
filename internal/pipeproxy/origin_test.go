package pipeproxy_test

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wslkit/skrog/internal/pipeproxy"
)

// echoEngine answers with exactly what the client sent, after its half-close.
func echoEngine(t *testing.T) *echoServer {
	return newServer(t, func(c net.Conn) {
		b, _ := io.ReadAll(c)
		c.Write(b)
	})
}

// sendThrough connects to the proxy, sends payload, half-closes and returns
// what comes back.
func sendThrough(t *testing.T, addr string, payload []byte) string {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	c.Write(payload)
	c.(*net.TCPConn).CloseWrite()
	b, _ := io.ReadAll(c)
	return string(b)
}

// originProxy relays like the default handler and reports each connection's
// origin as the handler saw it.
func originProxy(t *testing.T, engine *echoServer) (string, <-chan string) {
	t.Helper()
	seen := make(chan string, 4)
	srv := &pipeproxy.Server{Origins: true, Dialer: engine.dialer(), Handler: func(c net.Conn, e io.ReadWriteCloser) error {
		seen <- pipeproxy.OriginOf(c)
		return pipeproxy.Relay(c, e)
	}}
	addr, stop := startProxy(t, srv)
	t.Cleanup(stop)
	return addr, seen
}

func TestOriginPreambleIsReadAndStripped(t *testing.T) {
	addr, seen := originProxy(t, echoEngine(t))
	pre, err := pipeproxy.OriginPreamble("Ubuntu-24.04")
	if err != nil {
		t.Fatal(err)
	}
	if got := sendThrough(t, addr, append(pre, "GET /_ping"...)); got != "GET /_ping" {
		t.Errorf("engine saw %q; want the request without the preamble", got)
	}
	if o := <-seen; o != "Ubuntu-24.04" {
		t.Errorf("origin = %q", o)
	}
}

// A Windows client sends no preamble and must be relayed byte for byte.
func TestNoPreambleIsUntouched(t *testing.T) {
	addr, seen := originProxy(t, echoEngine(t))
	if got := sendThrough(t, addr, []byte("GET /_ping HTTP/1.1\r\n\r\n")); got != "GET /_ping HTTP/1.1\r\n\r\n" {
		t.Errorf("engine saw %q", got)
	}
	if o := <-seen; o != "" {
		t.Errorf("origin = %q for a Windows client", o)
	}
}

// A malformed preamble closes the connection: nothing reaches the engine and
// the handler never runs.
func TestMalformedPreambleIsRefused(t *testing.T) {
	for name, payload := range map[string]string{
		"bad name":     "\x00skrog-origin/1 distro=../etc\nGET /",
		"no newline":   "\x00skrog-origin/1 distro=Ubuntu",
		"wrong magic":  "\x00something-else\nGET /",
		"no distro":    "\x00skrog-origin/1 name=Ubuntu\nGET /",
		"overlong":     "\x00skrog-origin/1 distro=" + strings.Repeat("a", 200) + "\nGET /",
		"empty distro": "\x00skrog-origin/1 distro=\nGET /",
	} {
		t.Run(name, func(t *testing.T) {
			addr, seen := originProxy(t, echoEngine(t))
			if got := sendThrough(t, addr, []byte(payload)); got != "" {
				t.Errorf("relayed %q", got)
			}
			select {
			case o := <-seen:
				t.Errorf("handler ran with origin %q", o)
			default:
			}
		})
	}
}

func TestOriginPreambleRefusesBadNames(t *testing.T) {
	for _, n := range []string{"", ".", "..", "a/b", `a\b`, "a b", "a\nb", strings.Repeat("x", 65)} {
		if _, err := pipeproxy.OriginPreamble(n); err == nil {
			t.Errorf("OriginPreamble(%q) accepted", n)
		}
	}
	for _, n := range []string{"Ubuntu", "Ubuntu-24.04", "my_distro.2"} {
		if _, err := pipeproxy.OriginPreamble(n); err != nil {
			t.Errorf("OriginPreamble(%q): %v", n, err)
		}
	}
}

// originSink records what the audit path reports.
type originSink struct {
	mu      sync.Mutex
	origins []string
}

func (s *originSink) Observe(start time.Time, method, path, rawQuery string, status int, err error) {
	s.ObserveFrom("(plain Observe)", start, method, path, rawQuery, status, err)
}

func (s *originSink) ObserveFrom(origin string, _ time.Time, method, path, _ string, _ int, _ error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.origins = append(s.origins, origin+" "+method+" "+path)
}

// The audit record of a relayed request names its distro (#656); a Windows
// client's does not.
func TestAuditRecordsTheOrigin(t *testing.T) {
	engine := newServer(t, func(c net.Conn) {
		br := bufio.NewReader(c)
		for {
			req, err := http.ReadRequest(br)
			if err != nil {
				return
			}
			io.Copy(io.Discard, req.Body)
			io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nOK")
		}
	})
	sink := &originSink{}
	addr, stop := startProxy(t, &pipeproxy.Server{Origins: true, Dialer: engine.dialer(), Handler: pipeproxy.RewriteBindsAudited(sink)})
	defer stop()

	pre, _ := pipeproxy.OriginPreamble("Ubuntu")
	req := "GET /_ping HTTP/1.1\r\nHost: d\r\nConnection: close\r\n\r\n"
	sendThrough(t, addr, append(pre, req...))
	sendThrough(t, addr, []byte(req))

	sink.mu.Lock()
	defer sink.mu.Unlock()
	got := strings.Join(sink.origins, " | ")
	if !strings.Contains(got, "Ubuntu GET /_ping") || !strings.Contains(got, "(plain Observe) GET /_ping") {
		t.Errorf("audit saw %q; want one record from Ubuntu and one plain", got)
	}
}

// Without Origins a server is a byte relay: a leading NUL is data.
func TestOriginsOffRelaysANulLeadVerbatim(t *testing.T) {
	engine := echoEngine(t)
	addr, stop := startProxy(t, &pipeproxy.Server{Dialer: engine.dialer()})
	defer stop()
	payload := "\x00skrog-origin/1 distro=Ubuntu\nrest"
	if got := sendThrough(t, addr, []byte(payload)); got != payload {
		t.Errorf("engine saw %q", got)
	}
}
