//go:build !windows

package winproxy

import (
	"context"
	"errors"
)

// Off Windows there are no Windows proxy settings: a direct connection.
func current() (Settings, error) { return Settings{}, nil }

func forURL(context.Context, Settings, string) (string, string, error) {
	return "", "", errors.New("proxy scripts are resolved on Windows only")
}
