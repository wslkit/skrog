package pipeproxy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/wslkit/skrog/internal/apibody"
	"github.com/wslkit/skrog/internal/winpath"
)

// AuditSink observes each proxied request for the audit log (#121). It is a
// structural interface so pipeproxy stays decoupled from the audit package; a
// nil sink disables auditing entirely (the default).
type AuditSink interface {
	Observe(start time.Time, method, path, rawQuery string, status int, err error)
}

// Gate judges a container-create request before it reaches the engine (#120).
// Structural, like AuditSink, so pipeproxy stays decoupled from the policy
// package; a nil gate disables admission control entirely (the default).
//
// It sees the body as the client sent it, before bind paths are translated,
// because a rule about where mounts may come from is written in the Windows
// terms the user typed.
//
// The map is the LIVE request body, passed without copying so that judging a
// request costs nothing on the hot path. Three consequences for an
// implementation:
//
//   - Do not mutate it. This interface decides; it does not edit.
//   - Do not retain it past the call. Bind-path translation rewrites the same
//     map immediately afterwards, so a reference kept for a log would later
//     read as translated.
//   - **Read fields with internal/apibody, never with body["Image"].** The map
//     has the keys the client sent, and dockerd decodes into structs, so it
//     honours `{"image": …}` and `{"IMAGE": …}` identically. An exact-key
//     lookup misses both and the daemon acts on a field the gate never saw.
//     Keys are deliberately not rewritten here, because several Docker objects
//     (Labels, Volumes, PortBindings) are keyed by DATA and folding their case
//     would corrupt the request. Bodies that spell a guarded field two ways are
//     refused before any gate runs.
type Gate interface {
	DenyCreate(body map[string]any) (reason string, denied bool)
}

// RewriteBinds is a Server.Handler that translates Windows bind paths on their
// way to the engine, then gets out of the way.
//
// Spike A (#2) established why this is necessary and where it must happen: the
// daemon rejects "C:\src:/app" itself, and the CLI forwards the spec untouched,
// so the proxy is the only place left. It must also be surgical — every other
// byte has to pass through unaltered, because Docker hijacks connections for
// exec, attach, and logs, and a hijacked stream is not HTTP at all.
//
// The handler therefore proxies HTTP only until the engine signals a hijack,
// then reverts to a raw byte relay for the life of the connection.
func RewriteBinds(client net.Conn, engine io.ReadWriteCloser) error {
	return rewriteBinds(client, engine, nil, nil, nil)
}

// RewriteBindsAudited is RewriteBinds with an audit sink wired in, for use as a
// Server.Handler when the audit log is enabled.
func RewriteBindsAudited(sink AuditSink) func(net.Conn, io.ReadWriteCloser) error {
	return func(c net.Conn, e io.ReadWriteCloser) error { return rewriteBinds(c, e, sink, nil, nil) }
}

// RewriteBindsGuarded is RewriteBinds with an audit sink and an admission gate
// (#120). Either may be nil.
func RewriteBindsGuarded(sink AuditSink, gate Gate) func(net.Conn, io.ReadWriteCloser) error {
	return func(c net.Conn, e io.ReadWriteCloser) error { return rewriteBinds(c, e, sink, gate, nil) }
}

// RewriteBindsProvenanced adds image provenance (#343): the bridge records
// where an image came from when a pull it allowed completes, and consults that
// record when a container create names one. Any of the three may be nil.
func RewriteBindsProvenanced(sink AuditSink, gate Gate, prov Provenance) func(net.Conn, io.ReadWriteCloser) error {
	return func(c net.Conn, e io.ReadWriteCloser) error { return rewriteBinds(c, e, sink, gate, prov) }
}

// Provenance is the optional hook that records and answers "where did this
// image come from" (#343).
//
// An interface here, implemented in cmd/skrog, because answering needs two
// things this package deliberately does not own: the state dir the record
// lives in, and a second connection to the engine to resolve a reference to an
// image ID. The gate stays a pure judgement over values.
type Provenance interface {
	// RecordPull is called after a pull this gate ALLOWED has been relayed
	// with a success status. The reference is as the client wrote it.
	RecordPull(ref string)

	// Attributable resolves a reference to an image ID and reports whether
	// this machine has a record of where it came from. An empty id means the
	// reference could not be resolved -- usually because the image is not
	// present yet, which is not the same as unattributable.
	Attributable(ref string) (id string, known bool)
}

// ProvenanceGate is the judgement half, asserted separately from ImageGate so
// that adding it cannot silently un-implement that interface -- see the NOTE
// on ImageGate, which is about exactly this hazard.
type ProvenanceGate interface {
	DenyUnattributableImage(ref, id string, known bool) (reason string, denied bool)
}

const (
	// bodyGrace is how long a final response waits for the request body to
	// finish forwarding before the connection is written off.
	bodyGrace = 250 * time.Millisecond

	// abandonGrace bounds the wait for the body writer to notice it has been
	// cut off. See abandonBody: the point is that this wait ENDS.
	abandonGrace = 5 * time.Second
)

// abandonBody tears down a request body that is still streaming after the
// engine has already answered, and waits — bounded — for its writer to exit.
//
// The writer is `bodySent <- req.Write(engine)`, and req.Write does two things
// that can block: it READS req.Body, which reads the client, and it WRITES to
// the engine. This used to close only the engine and then wait forever:
//
//	engine.Close()
//	<-bodySent
//
// which unblocks a writer stuck on the write and does nothing at all for one
// stuck on the read. A client that stalls mid-upload — a laptop that sleeps
// during `docker build`, a dropped VPN, a killed CLI — parks req.Write in a
// Read that never returns, so <-bodySent never returns, so rewriteBinds never
// returns, so Server.handle never runs `s.clients.Add(-1)`.
//
// The cost of that is out of all proportion to the cause: ActiveConns stays
// above zero for the life of the process, maybeIdleStop vetoes on "open client
// connections" forever, and the idle-timeout feature is silently dead with
// nothing in the log to say so. Serve's wg.Wait() never completes either, so
// shutdown hangs holding the single-instance lock — which the comment above
// Serve says must not happen.
//
// So: cut BOTH sides, and bound the wait.
//
// A read deadline in the past is what reaches the read. It makes the in-flight
// Read return immediately and every later one fail, which is exactly right
// here — the caller has already set resp.Close, so this connection is finished
// either way.
//
// The bounded select is the belt to that pair of braces. If the writer is
// wedged on something neither close reached, leaking one goroutine is strictly
// better than not returning: a leaked goroutine costs a little memory, while
// not returning disables idle-stop for every user of this process.
func abandonBody(client net.Conn, engine io.ReadWriteCloser, bodySent <-chan error) {
	engine.Close()
	if client != nil {
		// Errors are not actionable: the deadline is best-effort on a
		// connection already being discarded, and a transport that does not
		// support deadlines still gets the engine close and the bound below.
		_ = client.SetReadDeadline(time.Now())
	}
	select {
	case <-bodySent:
	case <-time.After(abandonGrace):
		trace("REQ body writer did not exit within %s; abandoning it", abandonGrace)
	}
}

func rewriteBinds(client net.Conn, engine io.ReadWriteCloser, audit AuditSink, gate Gate, prov Provenance) error {
	audit = withOrigin(audit, client)
	root := distroRootOf(client)
	resolve := distroResolveOf(client)
	var distro string
	if root != nil {
		distro = OriginOf(client)
	}
	clientR := bufio.NewReader(client)
	engineR := bufio.NewReader(engine)

	responsesRelayed := 0
	for {
		req, err := http.ReadRequest(clientR)
		if err != nil {
			// EOF is the ordinary end of a keep-alive connection.
			if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("read request: %w", err)
		}
		reqStart := time.Now()

		// Pulls and builds are judged before anything is forwarded. Unlike a
		// container create there is no body to rewrite — the reference is in
		// the query string — so this is a decision, not an edit (#322).
		if ig, ok := gate.(ImageGate); ok && gate != nil {
			var denied error
			if image, isPull := pullTarget(req); isPull {
				if reason, no := ig.DenyPull(image); no {
					denied = errors.New(reason)
				}
			} else if src, isImport := importSource(req); isImport {
				// `docker import <URL>`: the daemon downloads an image from
				// a host that names no registry.
				if reason, no := ig.DenyImport(src); no {
					denied = errors.New(reason)
				}
			} else if remote, isPlugin := pluginPullTarget(req); isPlugin {
				// Judged as a pull, because that is what it is (#420).
				if reason, no := ig.DenyPull(remote); no {
					denied = errors.New(reason)
				}
			} else if image, isPush := pushTarget(req); isPush {
				if reason, no := ig.DenyPush(image); no {
					denied = errors.New(reason)
				}
			} else if isImageBuild(req) {
				if reason, no := ig.DenyBuild(); no {
					denied = errors.New(reason)
				}
			}
			if denied != nil {
				observe(audit, reqStart, req, http.StatusForbidden, denied)
				trace("DENY %s %s: %v", req.Method, req.URL.Path, denied)
				return writeError(client, http.StatusForbidden, denied)
			}
		}

		// Before the gate, which has to judge the file that will be mounted.
		if resolve != nil && (isContainerCreate(req) || isVolumeCreate(req)) {
			if err := resolveLinks(req, resolve); err != nil {
				observe(audit, reqStart, req, http.StatusBadRequest, err)
				return writeError(client, http.StatusBadRequest, err)
			}
		}

		if isVolumeCreate(req) && (gate != nil || root != nil) {
			denied, err := rewriteVolumeCreate(req, gate, distro, root)
			switch {
			case denied != nil:
				observe(audit, reqStart, req, http.StatusForbidden, denied)
				trace("DENY %s %s: %v", req.Method, req.URL.Path, denied)
				return writeError(client, http.StatusForbidden, denied)
			case err != nil:
				observe(audit, reqStart, req, http.StatusBadRequest, err)
				return writeError(client, http.StatusBadRequest, err)
			}
		}

		if isExecCreate(req) && gate != nil {
			denied, err := judgeExecCreate(req, gate)
			switch {
			case denied != nil:
				observe(audit, reqStart, req, http.StatusForbidden, denied)
				trace("DENY %s %s: %v", req.Method, req.URL.Path, denied)
				return writeError(client, http.StatusForbidden, denied)
			case err != nil:
				observe(audit, reqStart, req, http.StatusBadRequest, err)
				return writeError(client, http.StatusBadRequest, err)
			}
		}

		if isContainerCreate(req) {
			denied, err := rewriteCreateBody(req, gate, prov, distro, root)
			switch {
			case denied != nil:
				// Admission control refused it (#120). 403 rather than 400:
				// the request is well-formed, this machine will not run it.
				// The reason reaches the user verbatim through the CLI.
				observe(audit, reqStart, req, http.StatusForbidden, denied)
				trace("DENY %s %s: %v", req.Method, req.URL.Path, denied)
				return writeError(client, http.StatusForbidden, denied)
			case err != nil:
				// Refusing is better than forwarding a mount the user did not
				// ask for; report it as the API would.
				observe(audit, reqStart, req, http.StatusBadRequest, err)
				return writeError(client, http.StatusBadRequest, err)
			}
		}

		// A container made earlier may use the distro's files, and the mount
		// that shows them to the engine is gone after `wsl --shutdown`. Without
		// it dockerd mounts an empty directory for a bind, and cannot mount a
		// volume at all. Not fatal: which containers need it is not known
		// here, and one that does not must still start.
		if root != nil && isContainerStart(req) {
			if _, err := root(); err != nil {
				trace("START %s: the distro's files are not visible to the engine: %v", req.URL.Path, err)
			}
		}

		// The body is forwarded eagerly regardless, so Expect: 100-continue is
		// pure interim-response noise downstream — strip it rather than teach
		// every layer about it (#90). Unsolicited 1xx are still handled below.
		req.Header.Del("Expect")

		trace("REQ %s %s", req.Method, req.URL.Path)
		// The body forwards concurrently with reading the response (#90): a
		// daemon that rejects a large upload early (Go servers drain at most
		// 256KB of an abandoned body) stops reading while we still stream —
		// sequential code blocked in Write and the client saw a dropped
		// connection instead of the daemon's 4xx. Reading in parallel salvages
		// that response; writing a request while reading its response on one
		// connection is ordinary HTTP.
		bodySent := make(chan error, 1)
		go func() { bodySent <- req.Write(engine) }()

		resp, err := http.ReadResponse(engineR, req)
		if err != nil {
			// The writer may be parked reading a client that has gone quiet,
			// which nothing the engine does can end, so this wait is bounded
			// like the one after a final response. A write error that arrives
			// within the grace is the better diagnosis; one that abandonBody
			// provokes is our own doing and says nothing.
			select {
			case werr := <-bodySent:
				if werr != nil {
					return fmt.Errorf("forward request: %w", werr)
				}
			case <-time.After(bodyGrace):
				abandonBody(client, engine, bodySent)
			}
			// EOF on the very first response means the engine never answered —
			// down, or a dead socket — which must surface, not be filtered as
			// an ordinary hang-up (#91).
			if responsesRelayed == 0 && (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)) {
				return fmt.Errorf("engine gave no response to %s: %w", req.URL.Path, ErrEngineUnreachable)
			}
			return fmt.Errorf("read response: %w", err)
		}

		// Interim 1xx responses (#90): each is a complete zero-body response;
		// treating one as THE response desynchronized the loop — the real
		// response was later parsed as if it answered the next request.
		// Forward each head and keep reading; 101 is final by definition (the
		// hijack upgrade).
		for resp.StatusCode >= 100 && resp.StatusCode < 200 && resp.StatusCode != http.StatusSwitchingProtocols {
			trace("RSP %d (interim) for %s", resp.StatusCode, req.URL.Path)
			if werr := writeResponseHead(client, resp); werr != nil {
				abandonBody(client, engine, bodySent)
				return werr
			}
			if resp, err = http.ReadResponse(engineR, req); err != nil {
				abandonBody(client, engine, bodySent)
				return fmt.Errorf("read response after interim: %w", err)
			}
		}

		// A final response in hand. Normally the body has long since been
		// forwarded; when the daemon answered early and stopped reading, the
		// writer may be blocked mid-body forever — the response itself is the
		// diagnosis, so a short grace and then the connection is written off:
		// unsent body bytes make its framing unusable for keep-alive anyway.
		bodyDone := false
		select {
		case werr := <-bodySent:
			bodyDone = true
			if werr != nil {
				trace("REQ body aborted by early response (%d): %v", resp.StatusCode, werr)
				resp.Close = true // unsendable remainder: never reuse this connection
			}
		case <-time.After(bodyGrace):
			trace("REQ body still streaming after early response (%d); abandoning the connection", resp.StatusCode)
			resp.Close = true
			// The engine side is torn down AFTER the response is relayed to
			// the client below; deferring the close here keeps the salvaged
			// body readable. Mark it so.
			defer abandonBody(client, engine, bodySent)
		}

		// A real response is in hand: the engine is answering, so later EOFs on
		// this connection are ordinary hang-ups, not "engine down" (#91).
		responsesRelayed++
		observe(audit, reqStart, req, resp.StatusCode, nil)

		trace("RSP %d ct=%s cl=%d chunked=%v hijack=%v for %s",
			resp.StatusCode, resp.Header.Get("Content-Type"), resp.ContentLength,
			len(resp.TransferEncoding) > 0, isHijack(resp), req.URL.Path)

		if isHijack(resp) {
			// Refuse the upgrade if the body writer is still live (#436).
			//
			// relayBuffered does clientR.Buffered()/Peek()/Discard(), and the
			// abandoned body writer is still inside req.Body reading the SAME
			// bufio.Reader -- two goroutines on one bufio.Reader, which has no
			// internal synchronisation. Corrupted buffer indices and a read
			// past the slice: the heap-corruption class of #166, which this
			// package already diagnosed and fixed once. The invariant that fix
			// established is stated a dozen lines below, and this path broke
			// it. It would also write to the engine concurrently with
			// req.Write, interleaving bytes on the hijacked stream.
			//
			// The teardown cannot save us here: it is deferred until AFTER
			// relayBuffered returns, so the overlap would last the whole
			// session -- an exec or attach, so potentially hours.
			//
			// Refusing is the conservative answer, and the asymmetry is what
			// decides it: a failed `docker exec` is visible, local and
			// retryable, while a corrupted heap is none of those. It is also
			// rare -- exec and attach carry little or no request body, so
			// reaching the grace at all means something is already wrong.
			if !bodyDone {
				resp.Body.Close()
				return fmt.Errorf("refusing to hijack %s: the request body is still "+
					"streaming after %s, and relaying now would share the client reader "+
					"with the body writer (#436)", req.URL.Path, bodyGrace)
			}

			// From here the connection carries a raw multiplexed stream, so
			// hand back the headers verbatim and stop parsing entirely.
			if err := writeResponseHead(client, resp); err != nil {
				resp.Body.Close()
				return err
			}
			return relayBuffered(client, engine, clientR, engineR)
		}

		// resp.Write streams the body as it arrives, which is what keeps
		// `docker logs -f` and pull progress incremental. But a streaming
		// response also needs a watchdog on the client: with a quiet source
		// (docker compose's /events subscription after the stack is down),
		// resp.Write blocks reading the engine and never touches the dead
		// client, so a vanished CLI would pin this relay open forever — found
		// as "idle stop deferred: open client connections" (#41), the same
		// half-open class as #35 on a new surface. The Peek doubles as the
		// wait for the client's next request, so exactly one goroutine reads
		// clientR at any moment.
		// The watchdog must own clientR alone. Arm it only once the body
		// writer has finished with it: on the abandoned-upload path above that
		// goroutine is still reading clientR, and a second reader corrupts the
		// bufio.Reader's internal state — heap corruption that surfaces later,
		// anywhere, including inside winio's IOCP processor (#166). That path
		// already set resp.Close, so the connection ends after this response
		// and there is nothing left for a watchdog to guard.
		var peekc chan error // nil: blocks forever in the select below
		if bodyDone {
			peekc = make(chan error, 1)
			go func() {
				_, err := clientR.Peek(1)
				peekc <- err
			}()
		}
		writec := make(chan error, 1)
		go func() { writec <- resp.Write(client) }()

		var werr error
		peeked := false
		select {
		case werr = <-writec:
		case perr := <-peekc:
			peeked = true
			if perr != nil {
				// Client is gone mid-stream. Closing the engine side unblocks
				// resp.Write; an ordinary disconnect, not a fault.
				engine.Close()
				<-writec
				resp.Body.Close()
				trace("DONE %s (client vanished mid-stream)", req.URL.Path)
				return nil
			}
			// Bytes arrived while the response still streams (a pipelined
			// request): unusual for a docker client, but just wait the write
			// out and loop. Note (#91) the watchdog does not re-arm for the
			// rest of this response — re-Peeking would need a second reader on
			// clientR and break the single-reader invariant. Accepted: the
			// docker CLI never pipelines, so this path is not reached in
			// practice, and a full client disconnect still surfaces as a write
			// error on the next response.
			werr = <-writec
		}
		if werr != nil {
			resp.Body.Close()
			return fmt.Errorf("forward response: %w", werr)
		}
		resp.Body.Close()
		trace("DONE %s (close=%v)", req.URL.Path, resp.Close || req.Close)

		// A pull the gate allowed has now been relayed in full. Record where
		// it came from (#343).
		//
		// Here rather than at the response headers, because a pull is a stream
		// and the status says only that it started. Even so this is not proof
		// the image arrived -- docker reports a mid-stream pull failure inside
		// a 200 -- which is why RecordPull RESOLVES the reference against the
		// engine and records nothing when it cannot. A failed pull of an image
		// that is not present leaves no record; one that overwrote an existing
		// tag records the image that is actually there, which is the honest
		// answer to "what would a create run".
		if prov != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
			if image, isPull := pullTarget(req); isPull {
				prov.RecordPull(image)
			}
		}

		if resp.Close || req.Close {
			// The pending Peek goroutine unblocks when the caller closes the
			// client conn; its channel is buffered, so nothing leaks.
			return nil
		}
		if bodyDone && !peeked {
			// Wait for the client's next move — its next request's first byte,
			// or a close ending the keep-alive conversation — before looping,
			// so ReadRequest never shares clientR with a still-blocked Peek.
			if perr := <-peekc; perr != nil {
				if errors.Is(perr, io.EOF) || errors.Is(perr, net.ErrClosed) {
					return nil
				}
				return fmt.Errorf("await next request: %w", perr)
			}
		}
	}
}

// observe hands one completed request to the audit sink, if any. The sink
// decides what is worth recording; a nil sink is a no-op.
func observe(sink AuditSink, start time.Time, req *http.Request, status int, err error) {
	if sink == nil {
		return
	}
	sink.Observe(start, req.Method, req.URL.Path, req.URL.RawQuery, status, err)
}

// trace is debug logging for the relay and HTTP loop, enabled with
// SKROG_TRACE=1. It earned its keep diagnosing the docker-run-never-exits
// hang (a winio pipe cannot half-close), so it stays.
func trace(format string, args ...any) {
	if os.Getenv("SKROG_TRACE") == "" {
		return
	}
	fmt.Fprintf(os.Stderr, "TRACE "+format+"\n", args...)
}

// containerCreatePath matches /containers/create with or without the version
// prefix the CLI normally sends (/v1.55/containers/create).
var containerCreatePath = regexp.MustCompile(`^(/v[0-9.]+)?/containers/create$`)

func isContainerCreate(req *http.Request) bool {
	return req.Method == http.MethodPost && containerCreatePath.MatchString(req.URL.Path)
}

// containerStartPath matches the calls that mount a container's volumes again.
var containerStartPath = regexp.MustCompile(`^(/v[0-9.]+)?/containers/[^/]+/(start|restart)$`)

func isContainerStart(req *http.Request) bool {
	return req.Method == http.MethodPost && containerStartPath.MatchString(req.URL.Path)
}

// volumeCreatePath matches POST /volumes/create (#419).
var volumeCreatePath = regexp.MustCompile(`^(/v[0-9.]+)?/volumes/create$`)

func isVolumeCreate(req *http.Request) bool {
	return req.Method == http.MethodPost && volumeCreatePath.MatchString(req.URL.Path)
}

// VolumeGate judges volume creation.
//
// Separate from Gate because the body is a different shape and only one rule
// applies -- a volume carries no image, capabilities or namespaces. A gate
// that does not implement it leaves volumes unjudged, which is what every gate
// did before #419.
type VolumeGate interface {
	// DenyVolumeCreate judges a POST /volumes/create body. A local-driver
	// volume can name a host path through DriverOpts (type=none, o=bind,
	// device=...), which allow-bind-sources must reach: the container create
	// that follows carries only the volume's name, and a name is not a path.
	DenyVolumeCreate(body map[string]any) (reason string, denied bool)
}

// rewriteVolumeCreate asks the gate about a volume create and, for a connection
// from an integrated WSL distro, points a device that is the distro's own path
// at where the engine sees it. distro and root are as for rewriteCreateBody.
//
// From Windows nothing is rewritten. The device is a GUEST path, because
// dockerd is what will open it -- so it must not be translated, and the gate
// maps it back to Windows form itself for comparison against the allowlist.
func rewriteVolumeCreate(req *http.Request, gate Gate, distro string, root func() (string, error)) (denied, err error) {
	if vg, ok := gate.(VolumeGate); ok {
		denied, err := judgeBody(req, "volume create", func(body map[string]any) (string, bool) {
			if distro != "" {
				opts, _ := apibody.Map(body, "DriverOpts")
				mapDistroDevice(apibody.String(body, "Driver"), opts, intoUNC(distro)) // cannot fail
			}
			return vg.DenyVolumeCreate(body)
		})
		if denied != nil || err != nil {
			return denied, err
		}
	}
	if root == nil || req.Body == nil {
		return nil, nil
	}

	raw, err := io.ReadAll(req.Body)
	req.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("read volume create body: %w", err)
	}
	req.Body = io.NopCloser(bytes.NewReader(raw))
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body map[string]any
	if err := dec.Decode(&body); err != nil {
		return nil, nil // empty, or for the engine to reject
	}
	opts, _ := apibody.Map(body, "DriverOpts")
	changed, err := mapDistroDevice(apibody.String(body, "Driver"), opts, intoRoot(root))
	if err != nil || !changed {
		return nil, err
	}
	return nil, setBody(req, body)
}

// setBody replaces a request's JSON body.
func setBody(req *http.Request, body map[string]any) error {
	out, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("re-encode request body: %w", err)
	}
	req.Body = io.NopCloser(bytes.NewReader(out))
	req.ContentLength = int64(len(out))
	// The rewrite changes the length, so a stale Content-Length header would
	// desynchronize the stream. Drop any chunked framing for the same reason.
	req.Header.Del("Content-Length")
	req.TransferEncoding = nil
	return nil
}

// execCreatePath matches POST /containers/{id}/exec (#581). The id is a name
// or an ID, so anything but a separator.
var execCreatePath = regexp.MustCompile(`^(/v[0-9.]+)?/containers/[^/]+/exec$`)

func isExecCreate(req *http.Request) bool {
	return req.Method == http.MethodPost && execCreatePath.MatchString(req.URL.Path)
}

// ExecGate judges exec creation (#581).
//
// Separate from Gate for the reason VolumeGate is: a different body, and a
// gate that does not implement it leaves exec unjudged, which is what every
// gate did before #581.
type ExecGate interface {
	// DenyExec judges a POST /containers/{id}/exec body. `docker exec
	// --privileged` asks for there what `docker run --privileged` asks for at
	// create, and a rule that judges only one of them judges neither.
	DenyExec(body map[string]any) (reason string, denied bool)
}

// judgeExecCreate reads the body, asks the gate, and restores it either way.
func judgeExecCreate(req *http.Request, gate Gate) (denied, err error) {
	eg, ok := gate.(ExecGate)
	if !ok {
		return nil, nil
	}
	return judgeBody(req, "exec create", eg.DenyExec)
}

// judgeBody is the read-only half both judgements share: read the JSON body,
// restore it for forwarding, refuse an ambiguous one, and ask judge.
func judgeBody(req *http.Request, what string, judge func(map[string]any) (string, bool)) (denied, err error) {
	if req.Body == nil {
		return nil, nil
	}
	raw, err := io.ReadAll(req.Body)
	req.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("read %s body: %w", what, err)
	}
	req.Body = io.NopCloser(bytes.NewReader(raw))
	if len(raw) == 0 {
		return nil, nil
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body map[string]any
	if err := dec.Decode(&body); err != nil {
		// Not JSON we understand. Pass it to the engine, which will reject it
		// far more precisely than a guess here would.
		return nil, nil
	}
	// Same reasoning as container create: a body that spells a guarded field
	// two ways would have the gate judge one and the daemon act on the other.
	if field, bad := apibody.Ambiguous(raw); bad {
		return errors.New("request body spells " + field +
			" more than one way; refusing rather than guessing which the engine would use"), nil
	}
	if reason, no := judge(body); no {
		return errors.New(reason), nil
	}
	return nil, nil
}

// isHijack reports whether the connection stops being HTTP after this response.
//
// Only 101 Switching Protocols qualifies. An earlier version also treated the
// docker stream content-types (application/vnd.docker.raw-stream,
// .multiplexed-stream) as hijacks — and that corrupted `docker logs`: those
// responses are ordinary HTTP whose *chunked body* carries the multiplexed
// frames, so relaying them raw forwards the chunk framing as if it were
// payload. The CLI then reads a chunk-size line as a demux header and dies
// with "unrecognized stream: 102" — 102 being ASCII 'f', the chunk-size line
// of a 15-byte log frame. Found by the e2e suite's logs -f stage.
//
// A 200-with-stream-content-type response (attach without an Upgrade header)
// is forwarded as normal HTTP instead: the engine→client stream works, and
// the client→engine direction of a non-upgraded attach is knowingly
// unsupported — the docker CLI always upgrades for interactive use.
func isHijack(resp *http.Response) bool {
	return resp.StatusCode == http.StatusSwitchingProtocols
}

// rewriteCreateBody translates bind paths in a container-create request.
//
// The body is decoded into a generic map rather than a typed struct so that
// fields this code does not know about survive untouched — the engine API grows
// every release, and silently dropping a caller's option would be far worse
// than not translating a path. json.Number likewise preserves numeric literals
// exactly instead of round-tripping them through float64.
//
// distro and root are set for a connection relayed from an integrated WSL
// distro (#656): that distro's own paths are judged in their Windows spelling
// and sent to the engine under root.
func rewriteCreateBody(req *http.Request, gate Gate, prov Provenance, distro string, root func() (string, error)) (denied, err error) {
	if req.Body == nil {
		return nil, nil
	}
	raw, err := io.ReadAll(req.Body)
	req.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("read create body: %w", err)
	}
	if len(raw) == 0 {
		req.Body = io.NopCloser(bytes.NewReader(raw))
		return nil, nil
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body map[string]any
	if err := dec.Decode(&body); err != nil {
		// Not JSON we understand: pass it through and let the engine judge it.
		req.Body = io.NopCloser(bytes.NewReader(raw))
		return nil, nil
	}

	// A body that spells a guarded field two ways is refused before anything
	// judges it. dockerd decodes into structs, where case is ignored and the
	// LAST spelling wins; a decoded map keeps both and loses the order, so the
	// gate would judge one spelling while the daemon acted on the other.
	// Refusing is the only honest answer -- see internal/apibody.
	if field, bad := apibody.Ambiguous(raw); bad {
		return errors.New("request body spells " + field +
			" more than one way; refusing rather than guessing which the engine would use"), nil
	}

	// Admission control runs BEFORE translation (#120), so a rule about where
	// bind mounts may come from sees the Windows path the user typed rather
	// than the /mnt/c form the engine will get.
	if gate != nil {
		judged := body
		if distro != "" {
			// A second decode of the same bytes: the gate sees the distro's
			// paths in their Windows spelling, the engine gets the real ones.
			judged = nil
			d := json.NewDecoder(bytes.NewReader(raw))
			d.UseNumber()
			if err := d.Decode(&judged); err != nil {
				return nil, fmt.Errorf("decode create body: %w", err)
			}
			gateView(judged, distro)
		}
		if reason, no := gate.DenyCreate(judged); no {
			return errors.New(reason), nil
		}
	}

	// Provenance judges the same create on a different question: not "is this
	// reference allowed" but "does this machine know where these BYTES came
	// from" (#343). A reference is a mutable label, so the first question
	// passes for an image that was loaded from a tarball and renamed.
	//
	// Read through apibody for the reason the Gate doc gives at length: dockerd
	// honours `image`, `Image` and `IMAGE` identically, and an exact-key lookup
	// misses two of the three.
	if prov != nil {
		if pg, ok := gate.(ProvenanceGate); ok && gate != nil {
			ref := apibody.String(body, "Image")
			id, known := prov.Attributable(ref)
			if reason, no := pg.DenyUnattributableImage(ref, id, known); no {
				return errors.New(reason), nil
			}
		}
	}

	changed, err := translateHostConfig(body, root)
	if err != nil {
		return nil, err
	}
	if !changed {
		req.Body = io.NopCloser(bytes.NewReader(raw))
		return nil, nil
	}

	return nil, setBody(req, body)
}

// translateHostConfig rewrites HostConfig.Binds and the source of any bind-type
// entry in HostConfig.Mounts, reporting whether anything changed.
func translateHostConfig(body map[string]any, root func() (string, error)) (bool, error) {
	hc, ok := apibody.Map(body, "HostConfig")
	if !ok {
		return false, nil
	}

	var changed bool

	if rawBinds, ok := apibody.Slice(hc, "Binds"); ok {
		binds := make([]string, 0, len(rawBinds))
		for _, b := range rawBinds {
			s, ok := b.(string)
			if !ok {
				return false, fmt.Errorf("HostConfig.Binds contains a non-string entry")
			}
			binds = append(binds, s)
		}
		translated, err := translateBindList(binds, root)
		if err != nil {
			return false, err
		}
		for i := range translated {
			if translated[i] != binds[i] {
				changed = true
			}
		}
		if changed {
			next := make([]any, len(translated))
			for i, s := range translated {
				next[i] = s
			}
			apibody.SetField(hc, "Binds", next)
		}
	}

	// --mount syntax, and what compose emits for long-form volumes.
	if mounts, ok := apibody.Slice(hc, "Mounts"); ok {
		for _, m := range mounts {
			mount, ok := m.(map[string]any)
			if !ok {
				continue
			}
			// Only bind mounts name a host path; a volume's Source is a name.
			// An npipe mount (`--mount type=npipe,src=\\.\pipe\docker_engine`)
			// is the Windows spelling of "bind me the engine socket" (#164).
			t, _ := mount["Type"].(string)
			if root != nil && strings.EqualFold(apibody.String(mount, "Type"), "volume") {
				driver, opts := inlineVolumeOptions(mount)
				did, err := mapDistroDevice(driver, opts, intoRoot(root))
				if err != nil {
					return false, err
				}
				changed = changed || did
				continue
			}
			if t != "bind" && t != "npipe" {
				continue
			}
			src, ok := mount["Source"].(string)
			if !ok || src == "" {
				continue
			}
			translated, err := winpath.ToWSL(src)
			if err != nil {
				return false, err
			}
			if root != nil && rewriteForDistro(translated) {
				r, err := root()
				if err != nil {
					return false, err
				}
				translated = underRoot(r, translated)
			}
			if t == "npipe" {
				mount["Type"] = "bind"
				changed = true
			}
			if translated != src {
				mount["Source"] = translated
				changed = true
			}
		}
	}

	return changed, nil
}

// writeResponseHead emits a status line and headers without touching the body,
// used when the connection is about to become a raw stream.
func writeResponseHead(w io.Writer, resp *http.Response) error {
	var b strings.Builder
	fmt.Fprintf(&b, "HTTP/1.1 %d %s\r\n", resp.StatusCode, http.StatusText(resp.StatusCode))
	if err := resp.Header.Write(&b); err != nil {
		return err
	}
	b.WriteString("\r\n")
	if _, err := io.WriteString(w, b.String()); err != nil {
		return fmt.Errorf("write hijack response head: %w", err)
	}
	return nil
}

// writeError reports a proxy-side refusal in the shape the Docker API uses, so
// the CLI prints a real message instead of "error during connect".
func writeError(w io.Writer, status int, cause error) error {
	payload, err := json.Marshal(map[string]string{"message": cause.Error()})
	if err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "HTTP/1.1 %d %s\r\n", status, http.StatusText(status))
	b.WriteString("Content-Type: application/json\r\n")
	fmt.Fprintf(&b, "Content-Length: %d\r\n", len(payload))
	b.WriteString("Connection: close\r\n\r\n")
	b.Write(payload)
	if _, werr := io.WriteString(w, b.String()); werr != nil {
		return werr
	}
	return nil
}

// relayBuffered switches to a raw byte relay, first flushing whatever the HTTP
// readers already pulled off the wire. Skipping that would silently swallow the
// first bytes of a hijacked stream — the kind of bug that looks like a hung
// `docker exec` rather than a lost buffer.
func relayBuffered(client net.Conn, engine io.ReadWriteCloser, clientR, engineR *bufio.Reader) error {
	if n := engineR.Buffered(); n > 0 {
		buf, err := engineR.Peek(n)
		if err != nil {
			return err
		}
		if _, err := client.Write(buf); err != nil {
			return err
		}
		engineR.Discard(n)
	}
	if n := clientR.Buffered(); n > 0 {
		buf, err := clientR.Peek(n)
		if err != nil {
			return err
		}
		if _, err := engine.Write(buf); err != nil {
			return err
		}
		clientR.Discard(n)
	}
	return Relay(client, engine)
}

// translateBindList maps each entry of HostConfig.Binds, reusing winpath's
// spec parsing so the delicate parts -- a Windows drive designator being part
// of the source rather than a separator, and a named volume never becoming a
// bind -- stay in one place.
func translateBindList(binds []string, root func() (string, error)) ([]string, error) {
	out := make([]string, len(binds))
	for i, b := range binds {
		t, err := winpath.TranslateBind(b)
		if err != nil {
			return nil, fmt.Errorf("bind %q: %w", b, err)
		}
		if t, err = distroBind(t, root); err != nil {
			return nil, fmt.Errorf("bind %q: %w", b, err)
		}
		out[i] = t
	}
	return out, nil
}

// ImageGate is an optional extension of Gate for requests that name an image
// without carrying a container-create body (#322).
//
// It exists because gating container creation is not the same guarantee as
// gating a registry. `POST /containers/create` is the only request the handler
// parsed until now, so a rule about which registries may be used stopped a
// blocked image from RUNNING but not from being PULLED — and on a backend whose
// whole premise is standing in for an administrator's registry allowlist, that
// gap is the difference between enforcing the policy and appearing to.
//
// A Gate that does not implement this is unaffected; pulls and builds pass as
// they always have.
type ImageGate interface {
	// DenyPull judges `docker pull` and the implicit pull inside `docker run`.
	// The image is the reference as the client wrote it.
	DenyPull(image string) (reason string, denied bool)

	// DenyBuild judges `docker build`. It takes no image because a Dockerfile
	// can pull from anywhere, which is exactly why it may need refusing: an
	// administrator's deployed WSL policy takes the same position, refusing
	// whenever an allowlist is active because it cannot attribute the traffic.
	DenyBuild() (reason string, denied bool)

	// DenyPush judges `docker push` and `docker plugin push`. The image is the
	// reference as it appears in the request path.
	//
	// A registry allowlist that gates only inbound traffic controls what may
	// ENTER the machine and says nothing about what leaves it — and leaving is
	// the direction that moves data off it (#353). An administrator's deployed
	// WSL policy refuses a push to a blocked registry, so gating here matches
	// it rather than Skrog inventing a second reading of what an allowlist
	// means.
	DenyPush(image string) (reason string, denied bool)

	// DenyImport judges `docker import <URL>`, where the daemon downloads an
	// image from a URL rather than a registry. The source is the URL as the
	// client sent it, credentials included, so an implementation must not
	// echo it into a reason unredacted. An import of a tarball the client
	// sends itself (fromSrc=-) is not judged.
	DenyImport(source string) (reason string, denied bool)
}

// NOTE for anyone adding a method to ImageGate: the handler reaches it through
// a TYPE ASSERTION, so a gate that is one method short does not fail to build.
// It silently stops being an ImageGate, and every pull, build and push then
// passes unjudged with nothing logged. Adding a method here is therefore a
// security-relevant edit.
//
// Each implementation carries a `var _ pipeproxy.ImageGate = ...` next to its
// own definition, which turns that silent gap into a compile error. Keep them.

var (
	imageCreatePath = regexp.MustCompile(`^(/v[0-9.]+)?/images/create$`)
	// A build reaches the daemon by one of two routes, and gating only the
	// first is gating nothing on a current CLI.
	//
	//   /build            the classic builder, now reachable only with
	//                     DOCKER_BUILDKIT=0, plus API clients that call it
	//                     directly (docker-py, and so Testcontainers' own
	//                     image build).
	//   /session, /grpc   BuildKit. buildx has been the default `docker build`
	//                     since Docker 23, and it never touches /build: it
	//                     opens a session and then hijacks /grpc to speak
	//                     BuildKit's protocol to the daemon.
	//
	// A live check against a machine with an allowlist deployed found exactly
	// that hole: `DOCKER_BUILDKIT=0 docker build` was refused and the ordinary
	// `docker build` next to it ran to completion, pulling `FROM busybox` off
	// docker.io with the allowlist forbidding it.
	buildPath = regexp.MustCompile(`^(/v[0-9.]+)?/(build|session|grpc)$`)

	// unattributablePath matches endpoints that can fetch or run an image
	// WITHOUT naming it anywhere this gate can judge (#322).
	//
	//   /services/create, /services/*/update, /swarm/init
	//       a swarm task pulls and runs an image from a TaskSpec this gate
	//       does not parse.
	//
	// They are refused on exactly the same ground as a build: with an allowlist
	// in force, traffic that cannot be attributed to an allowed registry must not
	// proceed. Refusing beats parsing a swarm TaskSpec and getting it subtly
	// wrong, which is how the first two bypasses in this file happened.
	//
	// The plugin endpoints are still here, but they are now the FALLBACK
	// rather than the rule (#420).
	//
	// Treating them as unattributable was wrong: /plugins/pull and
	// /plugins/{name}/upgrade name their registry in `remote`, which the
	// comment above said all along. Lumping them in with swarm meant they
	// inherited the BUILD default — allowed unless deny-unattributable-builds
	// is explicitly set — so a plain allow-registries let `docker plugin
	// install evil.example.com/p` through. A plugin gets host device and mount
	// access where an image gets a container, so that was a worse hole than the
	// build one the permissive default was chosen to tolerate.
	//
	// pluginPullTarget runs first and judges them as the pulls they are. They
	// reach here only when `remote` is absent — a malformed request, or a
	// shape we did not anticipate — and then the old conservative treatment
	// applies rather than passing unjudged. Fail closed on the case we cannot
	// read, judge precisely the case we can.
	unattributablePath = regexp.MustCompile(
		`^(/v[0-9.]+)?/(plugins/pull|plugins/.+/upgrade|services/create|services/.+/update|swarm/init)$`)

	// pluginPullPath matches the two endpoints that fetch a plugin from a
	// registry. `docker plugin install` is a pull followed by an enable, and
	// the pull is where the bytes come from.
	pluginPullPath = regexp.MustCompile(`^(/v[0-9.]+)?/plugins/(pull|.+/upgrade)$`)

	// pushPath matches `docker push` and `docker plugin push` (#353).
	//
	// The reference is in the PATH rather than the query, unescaped and
	// containing slashes — dockerd routes these as /images/{name:.*}/push — so
	// the capture is greedy up to the trailing /push. The tag rides in ?tag=
	// and is irrelevant here: an allowlist matches on the registry server.
	pushPath = regexp.MustCompile(`^(/v[0-9.]+)?/(?:images|plugins)/(.+)/push$`)
)

// pushTarget reports the image a push request names, if it is one.
func pushTarget(req *http.Request) (string, bool) {
	if req.Method != http.MethodPost {
		return "", false
	}
	m := pushPath.FindStringSubmatch(req.URL.Path)
	if m == nil {
		return "", false
	}
	// Path segments arrive percent-encoded for anything unusual; decode so the
	// gate judges the reference the daemon will act on, not its wire spelling.
	// A reference that will not decode is passed through as-is and the gate
	// fails it closed rather than this returning "not a push".
	if unescaped, err := url.PathUnescape(m[2]); err == nil {
		return unescaped, true
	}
	return m[2], true
}

// pullTarget reports the image a pull request names, if it is one.
//
// `fromImage` plus an optional `tag`. A request with `fromSrc` instead is an
// import, which names no registry; importSource judges the URL kind.
//
// It must read the reference the DAEMON will act on, and that is not simply the
// query string. dockerd calls httputils.ParseForm and then r.Form.Get, and Go's
// ParseForm merges an application/x-www-form-urlencoded BODY into r.Form ahead
// of the query values -- so the body wins. Reading only the query was a
// complete bypass of this gate:
//
//	POST /v1.44/images/create HTTP/1.1
//	Content-Type: application/x-www-form-urlencoded
//
//	fromImage=evil.example.com/bad&tag=latest
//
// With no query string at all this used to report isPull=false, the gate never
// ran, and the daemon pulled from a registry the allowlist forbids.
//
// The body is buffered and restored, so the request still forwards byte for
// byte -- the caller writes req.Body downstream.
// pluginPullTarget is the plugin reference a /plugins/pull or
// /plugins/{name}/upgrade is fetching (#420).
//
// The reference is in `remote`, plainly, which is why lumping these in with
// swarm as "unattributable" was wrong. A plugin is distributed as an image
// from a registry, so the answer goes to the same DenyPull the image rules
// already use: an allowlist that forbids a registry for `docker pull` and
// permits it for `docker plugin install` is not an allowlist, and a plugin
// gets host device and mount access where an image gets a container.
//
// The empty-remote case returns false rather than an empty reference, so a
// malformed request reaches the engine and is rejected there with a far better
// message than a guess here would produce.
func pluginPullTarget(req *http.Request) (remote string, isPluginPull bool) {
	if req.Method != http.MethodPost || !pluginPullPath.MatchString(req.URL.Path) {
		return "", false
	}
	// Same body-shadows-query precedence as pullTarget, for the same reason:
	// it is what dockerd does, and judging the other one judges nothing.
	get := formGet(req)
	if r := strings.TrimSpace(get("remote")); r != "" {
		return r, true
	}
	return "", false
}

func pullTarget(req *http.Request) (image string, isPull bool) {
	if req.Method != http.MethodPost || !imageCreatePath.MatchString(req.URL.Path) {
		return "", false
	}

	get := formGet(req)
	from := get("fromImage")
	if from == "" {
		return "", false
	}
	if tag := get("tag"); tag != "" && !strings.ContainsAny(from, "@") {
		// A digest arrives in `tag` too, and joining it with ":" produces a
		// reference no rule can read. Captured from a real `docker pull
		// ubuntu@sha256:...`:
		//
		//	fromImage=docker.io%2Flibrary%2Fubuntu&tag=sha256%3A1e622c5f...
		//
		// Composing that as "...ubuntu:sha256:1e622c5f..." loses the fact that
		// it IS a digest, so a require-digest rule refuses precisely the pull
		// it exists to encourage. Rejoin with "@" when the tag names a digest
		// algorithm.
		if isDigest(tag) {
			from += "@" + tag
		} else {
			from += ":" + tag
		}
	}
	return from, true
}

// formGet returns a lookup with dockerd's precedence for a request's form
// values: a urlencoded body value shadows the query string, because dockerd
// calls ParseForm and reads r.Form. See pullTarget for the bypass that reading
// only the query was.
func formGet(req *http.Request) func(string) string {
	get := req.URL.Query().Get
	if isFormEncoded(req) {
		if form, ok := formBody(req); ok {
			get = func(k string) string {
				if v, ok := form[k]; ok && len(v) > 0 {
					return v[0]
				}
				return req.URL.Query().Get(k)
			}
		}
	}
	return get
}

// importSource reports the URL a `docker import <URL>` asks the daemon to
// download.
//
// POST /images/create with no fromImage is an import, and dockerd reads
// fromSrc: "-" means the tarball is the request body, which the client already
// had, the same as `docker load`. Anything else is a URL the DAEMON fetches
// (a bare host gets "http://" put in front), and the result is tagged with
// `repo`. That is an image entering the machine from a host this gate never
// judged, so with allow-registries set it went straight past the allowlist.
//
// The values are compared exactly as dockerd compares them, untrimmed, so " -"
// is judged as the URL dockerd will try to fetch rather than waved through.
func importSource(req *http.Request) (src string, isURLImport bool) {
	if req.Method != http.MethodPost || !imageCreatePath.MatchString(req.URL.Path) {
		return "", false
	}
	get := formGet(req)
	if get("fromImage") != "" {
		return "", false // a pull; pullTarget judges it
	}
	src = get("fromSrc")
	if src == "" || src == "-" {
		return "", false
	}
	return src, true
}

// isDigest reports whether a `tag` value is really a digest — "algo:hex", the
// shape OCI uses. Deliberately shallow: this only has to decide how to rejoin
// the reference, and the gate that reads it does its own parsing.
func isDigest(tag string) bool {
	algo, hex, found := strings.Cut(tag, ":")
	if !found || hex == "" {
		return false
	}
	switch algo {
	case "sha256", "sha384", "sha512":
		return true
	}
	return false
}

// isFormEncoded reports whether the body is urlencoded, which is the only case
// where ParseForm reads it.
func isFormEncoded(req *http.Request) bool {
	ct := req.Header.Get("Content-Type")
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	return strings.EqualFold(strings.TrimSpace(ct), "application/x-www-form-urlencoded")
}

// formBody parses the urlencoded body and puts it back for forwarding.
func formBody(req *http.Request) (url.Values, bool) {
	if req.Body == nil {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(req.Body, maxFormBody))
	req.Body.Close()
	// Restore unconditionally: a read error must not also eat the request.
	req.Body = io.NopCloser(bytes.NewReader(raw))
	if err != nil {
		return nil, false
	}
	v, err := url.ParseQuery(string(raw))
	if err != nil {
		return nil, false
	}
	return v, true
}

// maxFormBody bounds the buffering above. A urlencoded /images/create body is a
// few dozen bytes in the only cases that exist; anything larger is not a form
// this gate needs to understand, and must not be read into memory on the
// strength of a header.
const maxFormBody = 1 << 20

// isImageBuild reports whether the request is a build, by either route.
//
// The BuildKit endpoints are build-only — nothing else in the Docker API uses
// /session or /grpc — so a gate that allows builds is unaffected by their being
// matched here, and only a gate that refuses builds sees them at all.
func isImageBuild(req *http.Request) bool {
	return req.Method == http.MethodPost &&
		(buildPath.MatchString(req.URL.Path) || unattributablePath.MatchString(req.URL.Path))
}
