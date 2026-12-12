package pipeproxy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// dialFailureDeadline bounds the whole reply: reading the request, draining a
// small body, writing the answer. A client that sends nothing in that time
// gets the close it always got.
const dialFailureDeadline = 2 * time.Second

// maxDrain is the most request body read before replying. Enough for any API
// call with a JSON body; a build context upload is larger, and that client
// sees its write fail and then the close, as before.
const maxDrain = 1 << 20

// replyEngineUnavailable answers one HTTP request on client with a 503 in the
// Docker API's error shape, {"message": "..."}, which the docker CLI prints as
// "Error response from daemon: <message>" (#609). It reads the request first,
// so a client still writing it is not cut off mid-write, and does nothing if
// what arrives is not an HTTP request.
func replyEngineUnavailable(client net.Conn, cause error) {
	client.SetDeadline(time.Now().Add(dialFailureDeadline))
	req, err := http.ReadRequest(bufio.NewReader(client))
	if err != nil {
		return
	}
	if req.Body != nil {
		io.Copy(io.Discard, io.LimitReader(req.Body, maxDrain))
		req.Body.Close()
	}

	body, _ := json.Marshal(map[string]string{"message": dialFailureMessage(cause)})
	resp := &http.Response{
		StatusCode:    http.StatusServiceUnavailable,
		ProtoMajor:    1,
		ProtoMinor:    1,
		Request:       req,
		Header:        http.Header{"Content-Type": {"application/json"}},
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Close:         true,
	}
	resp.Write(client)
}

// dialFailureMessage is the one line the user sees. A failed start quotes
// dockerd's log after its first line; that belongs in supervisor.log.
func dialFailureMessage(cause error) string {
	msg := cause.Error()
	if i := strings.IndexAny(msg, "\r\n"); i >= 0 {
		msg = msg[:i]
	}
	msg = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(msg), "Last log lines:"))
	return "skrog: the engine is not reachable: " + msg + " (`skrog doctor` says why)"
}
