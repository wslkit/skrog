package pipeproxy_test

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/wslkit/skrog/internal/pipeproxy"
	"github.com/wslkit/skrog/internal/policy"
)

// postExec drives one POST /containers/{id}/exec through the real bridge and
// reports what the client saw and whether the engine was reached.
func postExec(t *testing.T, gate pipeproxy.Gate, path, body string) (*http.Response, bool) {
	t.Helper()
	client, bridgeClient := net.Pipe()
	engineSide, bridgeEngine := net.Pipe()
	t.Cleanup(func() { client.Close(); engineSide.Close() })

	go pipeproxy.RewriteBindsGuarded(nil, gate)(bridgeClient, bridgeEngine)

	reached := make(chan struct{}, 1)
	go func() {
		br := bufio.NewReader(engineSide)
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			if line == "\r\n" {
				break
			}
		}
		reached <- struct{}{}
		engineSide.Write([]byte("HTTP/1.1 201 Created\r\nContent-Length: 0\r\n\r\n"))
		io.Copy(io.Discard, engineSide)
	}()

	req := "POST " + path + " HTTP/1.1\r\nHost: d\r\nContent-Type: application/json\r\n" +
		"Content-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body
	go client.Write([]byte(req))

	client.SetReadDeadline(time.Now().Add(10 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(client), nil)
	if err != nil {
		t.Fatalf("reading response: %v", err)
	}
	select {
	case <-reached:
		return resp, true
	default:
		return resp, false
	}
}

// End to end through the bridge with the real policy gate (#581):
// deny-privileged used to be judged only at create, so `docker exec
// --privileged` into a container it had allowed was never asked about.
func TestExecPrivilegedIsJudgedByTheBridge(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(policy.MachineDirEnv, t.TempDir())
	if err := os.WriteFile(filepath.Join(dir, "policy.yaml"), []byte("deny-privileged: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gate := policy.NewWatcher(dir)

	for _, path := range []string{"/v1.45/containers/web/exec", "/containers/0123abcd/exec"} {
		t.Run("exec --privileged is refused at "+path, func(t *testing.T) {
			resp, reached := postExec(t, gate, path, `{"Cmd":["sh"],"Privileged":true}`)
			if resp.StatusCode != http.StatusForbidden {
				t.Errorf("status = %d, want 403", resp.StatusCode)
			}
			if reached {
				t.Error("the request reached the engine; a denial must stop at the bridge")
			}
		})
	}

	t.Run("an ordinary exec passes through", func(t *testing.T) {
		resp, reached := postExec(t, gate, "/v1.45/containers/web/exec", `{"Cmd":["sh"],"User":"root"}`)
		if resp.StatusCode != http.StatusCreated {
			t.Errorf("status = %d, want 201", resp.StatusCode)
		}
		if !reached {
			t.Error("a permitted exec never reached the engine")
		}
	})

	t.Run("a body spelling Privileged twice is refused", func(t *testing.T) {
		resp, reached := postExec(t, gate, "/v1.45/containers/web/exec",
			`{"Cmd":["sh"],"Privileged":false,"privileged":true}`)
		if resp.StatusCode == http.StatusCreated || reached {
			t.Errorf("an ambiguous body reached the engine (status %d)", resp.StatusCode)
		}
	})

	t.Run("exec start is not an exec create", func(t *testing.T) {
		resp, reached := postExec(t, gate, "/v1.45/exec/abc/start", `{"Detach":false,"Privileged":true}`)
		if resp.StatusCode != http.StatusCreated || !reached {
			t.Errorf("exec start was judged (status %d, reached %v); only exec create carries the flag",
				resp.StatusCode, reached)
		}
	})
}
