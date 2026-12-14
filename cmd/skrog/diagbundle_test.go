package main

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/wslkit/skrog/internal/redact"
)

func readZip(t *testing.T, b []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(rc)
		rc.Close()
		files[f.Name] = string(data)
	}
	return files
}

func TestDiagnosticsBundleRedactsEveryFileAndSaysWhatItHolds(t *testing.T) {
	text := func(s string) func(context.Context) (string, error) {
		return func(context.Context) (string, error) { return s, nil }
	}
	items := []bundleItem{
		{"status.json", "skrog status", text(`{"stateDir":"C:\\Users\\jdoe\\AppData\\Local\\Skrog"}`)},
		{"config.txt", "skrog config", text("network.proxy = http://jdoe:hunter22@proxy.corp:8080\n")},
		{"logs/dockerd.log", "dockerd", text("pull with ghp" + "_aB3dE5fG7hI9jK1lM3nO5pQ7rS9tU1vW3xY5\n")},
		{"wsl-version.txt", "wsl --version", func(context.Context) (string, error) {
			return "", errors.New("wsl.exe not found")
		}},
		{"doctor.md", "partial", func(context.Context) (string, error) {
			return "half a report", errors.New("timed out")
		}},
	}
	var buf bytes.Buffer
	r := &redact.Redactor{UserName: "jdoe"}
	if err := writeDiagnostics(context.Background(), &buf, items, r, "1.2.3", time.Unix(0, 0)); err != nil {
		t.Fatal(err)
	}
	files := readZip(t, buf.Bytes())

	for name, body := range files {
		for _, secret := range []string{"jdoe", "hunter22", "ghp_aB3dE5"} {
			if strings.Contains(body, secret) {
				t.Errorf("%s still holds %q:\n%s", name, secret, body)
			}
		}
	}
	if _, ok := files["wsl-version.txt"]; ok {
		t.Error("an item that produced nothing was written as an empty file")
	}
	if !strings.Contains(files["doctor.md"], "half a report") || !strings.Contains(files["doctor.md"], "timed out") {
		t.Errorf("a partial item lost its output or its error:\n%s", files["doctor.md"])
	}

	m := files["manifest.txt"]
	for _, want := range []string{
		"skrog 1.2.3", "uploaded nowhere",
		"status.json", "config.txt", "logs/dockerd.log",
		"Could not be collected", "wsl-version.txt", "wsl.exe not found",
		"Never collected", "audit log", "config.json", "TLS keys",
		redact.KindURLCredentials + ": 1", redact.KindToken + ": 1", redact.KindUserName,
	} {
		if !strings.Contains(m, want) {
			t.Errorf("manifest is missing %q:\n%s", want, m)
		}
	}
}

func TestDiagnosticsItemsNeverReadCredentials(t *testing.T) {
	for _, it := range diagnosticsItems(`C:\skrog.exe`, "") {
		for _, bad := range []string{"config.json", "audit", "tls", "cert", "key"} {
			if strings.Contains(strings.ToLower(it.name), bad) {
				t.Errorf("bundle item %q looks like it reads %s", it.name, bad)
			}
		}
	}
}

func TestDoctorBundleRefusesOtherModes(t *testing.T) {
	for _, args := range [][]string{
		{"--bundle", "--json"},
		{"--bundle", "--report"},
		{"--bundle", "--fix"},
		{"--bundle", "a.zip", "b.zip"},
		{"stray"},
	} {
		if got := runDoctor(args); got != exitUsage {
			t.Errorf("doctor %v exited %d, want %d", args, got, exitUsage)
		}
	}
}
