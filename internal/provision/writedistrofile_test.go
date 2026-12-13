package provision

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wslkit/skrog/internal/wsl"
)

// argvWSL records each Exec's full argument list.
type argvWSL struct {
	wsl.WSL
	argv [][]string
}

func (a *argvWSL) Exec(_ context.Context, _, _ string, args ...string) (string, error) {
	a.argv = append(a.argv, append([]string(nil), args...))
	return "", nil
}

// A profile like C:\Users\O'Brien puts a quote in the state dir. The temp
// file's path must reach the copy as an argument, not inside the script,
// where the quote used to end the quoting early and fail every write.
func TestWriteDistroFilePassesPathsAsArguments(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "O'Brien $(id)")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	w := &argvWSL{}
	p := &Provisioner{WSL: w}
	opts := Options{Distro: "skrog-engine", StateDir: stateDir}

	if err := p.writeDistroFile(context.Background(), opts, "/etc/skrog/proxy.env", []byte("x")); err != nil {
		t.Fatalf("writeDistroFile: %v", err)
	}
	if len(w.argv) != 1 {
		t.Fatalf("Exec calls = %d, want 1", len(w.argv))
	}
	a := w.argv[0]
	if len(a) != 6 || a[0] != "sh" || a[1] != "-c" || a[3] != "sh" {
		t.Fatalf("argv = %q, want sh -c <script> sh <src> <dst>", a)
	}
	if strings.Contains(a[2], "O'Brien") || strings.Contains(a[2], "$(id)") {
		t.Errorf("the state dir reached the script text: %s", a[2])
	}
	if !strings.Contains(a[4], "O'Brien $(id)") || a[5] != "/etc/skrog/proxy.env" {
		t.Errorf("source and destination not passed as arguments: %q", a[4:])
	}
}
