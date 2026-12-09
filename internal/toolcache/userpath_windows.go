//go:build windows

package toolcache

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const environmentKey = `Environment`

type registryEnv struct{}

func newUserEnv() userEnv {
	return registryEnv{}
}

func (registryEnv) Path() (string, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, environmentKey, registry.QUERY_VALUE)
	if err != nil {
		return "", fmt.Errorf("toolcache: open HKCU\\Environment: %w", err)
	}
	defer func() { _ = k.Close() }()
	value, _, err := k.GetStringValue("Path")
	if errors.Is(err, registry.ErrNotExist) {
		return "", nil
	}
	return value, err
}

// SetPath writes REG_EXPAND_SZ unless the value is REG_SZ today. Windows
// expands the %VAR% entries of other tools only in REG_EXPAND_SZ. When the
// type is not known, it writes nothing, because a REG_EXPAND_SZ write would
// change what a REG_SZ value means.
func (registryEnv) SetPath(value string) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, environmentKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("toolcache: open HKCU\\Environment: %w", err)
	}
	defer func() { _ = k.Close() }()
	_, kind, err := k.GetStringValue("Path")
	switch {
	case err == nil && kind == registry.SZ:
		return k.SetStringValue("Path", value)
	case err == nil, errors.Is(err, registry.ErrNotExist):
		return k.SetExpandStringValue("Path", value)
	default:
		return fmt.Errorf("toolcache: read the type of the user PATH: %w", err)
	}
}

var sendMessageTimeout = windows.NewLazySystemDLL("user32.dll").NewProc("SendMessageTimeoutW")

func (registryEnv) Broadcast() error {
	const (
		hwndBroadcast   = 0xffff
		wmSettingChange = 0x001a
		smtoAbortIfHung = 0x0002
	)
	env, err := windows.UTF16PtrFromString("Environment")
	if err != nil {
		return err
	}
	//nolint:gosec // SendMessageTimeoutW takes the address of a UTF-16 string
	ret, _, callErr := sendMessageTimeout.Call(hwndBroadcast, wmSettingChange, 0,
		uintptr(unsafe.Pointer(env)), smtoAbortIfHung, 5000, 0)
	if ret == 0 {
		return fmt.Errorf("toolcache: broadcast WM_SETTINGCHANGE: %w", callErr)
	}
	return nil
}
