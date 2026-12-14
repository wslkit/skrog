package main

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/wslkit/skrog/internal/relocate"
)

func reportRelocateErrorText(t *testing.T, err error) (int, string) {
	t.Helper()
	r, w, perr := os.Pipe()
	if perr != nil {
		t.Fatal(perr)
	}
	old := os.Stderr
	os.Stderr = w
	done := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	code := reportRelocateError(err, false)
	w.Close()
	os.Stderr = old
	return code, <-done
}

// A --fast that falls back after stopping the engine and then finds too
// little space must not say "Nothing was changed": the engine is stopped.
func TestRelocateSpaceErrorAfterAStopSaysTheEngineIsStopped(t *testing.T) {
	short := &relocate.ErrNotEnoughSpace{Path: `D:\skrog`, Need: 2 << 30, Free: 1 << 30}

	code, out := reportRelocateErrorText(t, short)
	if code != exitNoSpace || !strings.Contains(out, "Nothing was changed") {
		t.Errorf("before any stop: code %d, output:\n%s", code, out)
	}

	code, out = reportRelocateErrorText(t, &relocate.ErrStopped{Dir: `C:\skrog`, Err: short})
	if code != exitNoSpace {
		t.Errorf("code = %d, want exitNoSpace", code)
	}
	if strings.Contains(out, "Nothing was changed") {
		t.Errorf("claims nothing changed about a stopped engine:\n%s", out)
	}
	for _, want := range []string{`unchanged at C:\skrog, and stopped`, "skrog start"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestRelocateStoppedErrorSaysHowToStart(t *testing.T) {
	code, out := reportRelocateErrorText(t, &relocate.ErrStopped{Dir: `C:\skrog`, Err: errors.New("exporting the engine: boom")})
	if code != exitError || !strings.Contains(out, "boom") || !strings.Contains(out, "skrog start") {
		t.Errorf("code %d, output:\n%s", code, out)
	}
}
