//go:build windows

package egress

import (
	"context"
	"errors"

	"golang.org/x/sys/windows/registry"
)

// internetSettings is the user's WinINET key, which the Windows settings
// application writes for a manual or automatic proxy.
const internetSettings = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`

// ReadSystemProxy reads the static proxy values of the user's Internet Settings
// from the registry by system calls (no cgo); ParseWinINET reads them. A missing
// value is unset.
func ReadSystemProxy(context.Context) (SystemProxy, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, internetSettings, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return SystemProxy{}, nil
	}
	if err != nil {
		return SystemProxy{}, err
	}
	defer func() { _ = k.Close() }()
	enable, _, err := k.GetIntegerValue("ProxyEnable")
	if err != nil && !errors.Is(err, registry.ErrNotExist) {
		return SystemProxy{}, err
	}
	str := func(name string) (string, error) {
		v, _, err := k.GetStringValue(name)
		if errors.Is(err, registry.ErrNotExist) {
			return "", nil
		}
		return v, err
	}
	server, err := str("ProxyServer")
	if err != nil {
		return SystemProxy{}, err
	}
	override, err := str("ProxyOverride")
	if err != nil {
		return SystemProxy{}, err
	}
	auto, err := str("AutoConfigURL")
	if err != nil {
		return SystemProxy{}, err
	}
	return ParseWinINET(uint32(enable), server, override, auto), nil
}
