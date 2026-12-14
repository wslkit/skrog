//go:build !windows

package winlisten

import "errors"

// List is Windows-only.
func List() ([]Listener, error) { return nil, errors.New("winlisten: Windows only") }
