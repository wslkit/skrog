//go:build !linux

// Keeps `go build ./...` green on Windows; the relay runs inside a WSL distro.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "skrog-relay runs inside a WSL distro; build with GOOS=linux")
	os.Exit(2)
}
