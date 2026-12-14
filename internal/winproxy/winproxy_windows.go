package winproxy

import (
	"context"
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	winhttp                          = windows.NewLazySystemDLL("winhttp.dll")
	procGetIEProxyConfigForCurrentUs = winhttp.NewProc("WinHttpGetIEProxyConfigForCurrentUser")
	procWinHttpOpen                  = winhttp.NewProc("WinHttpOpen")
	procWinHttpCloseHandle           = winhttp.NewProc("WinHttpCloseHandle")
	procWinHttpGetProxyForURL        = winhttp.NewProc("WinHttpGetProxyForUrl")
	procGlobalFree                   = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalFree")
)

// WINHTTP_CURRENT_USER_IE_PROXY_CONFIG
type ieProxyConfig struct {
	autoDetect    int32
	autoConfigURL *uint16
	proxy         *uint16
	proxyBypass   *uint16
}

// WINHTTP_AUTOPROXY_OPTIONS
type autoProxyOptions struct {
	flags                 uint32
	autoDetectFlags       uint32
	autoConfigURL         *uint16
	reserved              uintptr
	reservedDW            uint32
	autoLogonIfChallenged int32
}

// WINHTTP_PROXY_INFO
type proxyInfo struct {
	accessType  uint32
	proxy       *uint16
	proxyBypass *uint16
}

const (
	accessTypeNoProxy    = 1
	accessTypeNamedProxy = 3

	autoProxyAutoDetect = 0x1
	autoProxyConfigURL  = 0x2
	autoDetectDHCP      = 0x1
	autoDetectDNSA      = 0x2
)

// take reads and frees a string WinHTTP allocated for the caller.
func take(p *uint16) string {
	if p == nil {
		return ""
	}
	s := windows.UTF16PtrToString(p)
	procGlobalFree.Call(uintptr(unsafe.Pointer(p)))
	return s
}

func current() (Settings, error) {
	var c ieProxyConfig
	if r, _, err := procGetIEProxyConfigForCurrentUs.Call(uintptr(unsafe.Pointer(&c))); r == 0 {
		// No settings at all (a service account) reads as "no proxy".
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
			return Settings{}, nil
		}
		return Settings{}, fmt.Errorf("reading the Windows proxy settings: %w", err)
	}
	return Settings{
		AutoDetect: c.autoDetect != 0,
		PACURL:     take(c.autoConfigURL),
		Proxy:      take(c.proxy),
		Bypass:     take(c.proxyBypass),
	}, nil
}

// forURL asks WinHTTP which proxy a PAC script or auto-detection picks for
// target. It can take seconds (a WPAD lookup, a script download) and has no
// cancellation of its own, so it runs on its own goroutine and ctx bounds the
// wait; an abandoned call finishes and frees its memory by itself.
func forURL(ctx context.Context, s Settings, target string) (string, string, error) {
	type answer struct {
		proxy, bypass string
		err           error
	}
	ch := make(chan answer, 1)
	go func() {
		p, b, err := forURLSync(s, target)
		ch <- answer{p, b, err}
	}()
	select {
	case a := <-ch:
		return a.proxy, a.bypass, a.err
	case <-ctx.Done():
		return "", "", fmt.Errorf("no answer before the deadline: %w", ctx.Err())
	}
}

func forURLSync(s Settings, target string) (string, string, error) {
	agent, _ := windows.UTF16PtrFromString("skrog")
	h, _, err := procWinHttpOpen.Call(uintptr(unsafe.Pointer(agent)), accessTypeNoProxy, 0, 0, 0)
	if h == 0 {
		return "", "", fmt.Errorf("WinHttpOpen: %w", err)
	}
	defer procWinHttpCloseHandle.Call(h)

	opts := autoProxyOptions{autoLogonIfChallenged: 1}
	if s.PACURL != "" {
		u, err := windows.UTF16PtrFromString(s.PACURL)
		if err != nil {
			return "", "", err
		}
		opts.flags = autoProxyConfigURL
		opts.autoConfigURL = u
	} else {
		opts.flags = autoProxyAutoDetect
		opts.autoDetectFlags = autoDetectDHCP | autoDetectDNSA
	}
	t, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return "", "", err
	}
	var info proxyInfo
	if r, _, err := procWinHttpGetProxyForURL.Call(h, uintptr(unsafe.Pointer(t)),
		uintptr(unsafe.Pointer(&opts)), uintptr(unsafe.Pointer(&info))); r == 0 {
		return "", "", winhttpError(err)
	}
	proxy, bypass := take(info.proxy), take(info.proxyBypass)
	if info.accessType != accessTypeNamedProxy {
		return "", "", nil // DIRECT
	}
	return proxy, bypass, nil
}

// winhttpError names the failures a user can act on. WinHTTP's codes have no
// system message text, so without this they print as a bare number.
func winhttpError(err error) error {
	var errno windows.Errno
	if !errors.As(err, &errno) {
		return err
	}
	switch errno {
	case 12180:
		return errors.New("auto-detection found no proxy script (ERROR_WINHTTP_AUTODETECTION_FAILED)")
	case 12167:
		return errors.New("the setup script could not be downloaded (ERROR_WINHTTP_UNABLE_TO_DOWNLOAD_SCRIPT)")
	case 12166:
		return errors.New("the setup script failed to run (ERROR_WINHTTP_BAD_AUTO_PROXY_SCRIPT)")
	case 12002:
		return errors.New("timed out (ERROR_WINHTTP_TIMEOUT)")
	}
	return fmt.Errorf("WinHttpGetProxyForUrl: error %d", uint32(errno))
}
