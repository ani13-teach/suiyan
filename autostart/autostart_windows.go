//go:build windows

// Package autostart 管理 HKCU Run 开机启动项（当前用户机制，无需管理员权限）。
package autostart

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

var advapi32 = syscall.NewLazyDLL("advapi32.dll")

var (
	regOpenKey  = advapi32.NewProc("RegOpenKeyExW")
	regSetValue = advapi32.NewProc("RegSetValueExW")
	regDelete   = advapi32.NewProc("RegDeleteValueW")
	regQuery    = advapi32.NewProc("RegQueryValueExW")
	regClose    = advapi32.NewProc("RegCloseKey")
)

const (
	runKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`
	valueName  = "MimoVoice"
	regSz      = 1
	keyRead    = 0x20019
	keyWrite   = 0x20006
)

// Apply 写入或删除 HKCU Run 项。exePath 含空格时用引号包裹，
// 并附加 --autostart 参数（普通启动不延迟，仅登录启动时按配置延迟）。
func Apply(exePath string, enabled bool) error {
	if !enabled {
		return remove()
	}
	abs, err := filepath.Abs(exePath)
	if err != nil {
		return err
	}
	value := fmt.Sprintf("\"%s\" --autostart", abs)
	return set(value)
}

func set(value string) error {
	subKey, err := syscall.UTF16PtrFromString(runKeyPath)
	if err != nil {
		return err
	}
	var key uintptr
	if ret, _, _ := regOpenKey.Call(
		uintptr(0x80000001), // HKEY_CURRENT_USER
		uintptr(unsafe.Pointer(subKey)),
		0,
		keyWrite,
		uintptr(unsafe.Pointer(&key)),
	); ret != 0 {
		return fmt.Errorf("RegOpenKeyExW failed: %d", ret)
	}
	defer regClose.Call(key)

	name, _ := syscall.UTF16PtrFromString(valueName)
	data, err := syscall.UTF16FromString(value)
	if err != nil {
		return err
	}
	if ret, _, _ := regSetValue.Call(
		key,
		uintptr(unsafe.Pointer(name)),
		0,
		regSz,
		uintptr(unsafe.Pointer(&data[0])),
		uintptr(len(data)*2),
	); ret != 0 {
		return fmt.Errorf("RegSetValueExW failed: %d", ret)
	}
	return nil
}

func remove() error {
	subKey, err := syscall.UTF16PtrFromString(runKeyPath)
	if err != nil {
		return err
	}
	var key uintptr
	if ret, _, _ := regOpenKey.Call(
		uintptr(0x80000001),
		uintptr(unsafe.Pointer(subKey)),
		0,
		keyWrite,
		uintptr(unsafe.Pointer(&key)),
	); ret != 0 {
		return fmt.Errorf("RegOpenKeyExW failed: %d", ret)
	}
	defer regClose.Call(key)
	name, _ := syscall.UTF16PtrFromString(valueName)
	if ret, _, _ := regDelete.Call(key, uintptr(unsafe.Pointer(name))); ret != 0 && ret != 2 /* ERROR_FILE_NOT_FOUND */ {
		return fmt.Errorf("RegDeleteValueW failed: %d", ret)
	}
	return nil
}

// IsEnabled 查询当前是否已注册开机启动（返回命令行值）。
func IsEnabled() (string, bool, error) {
	subKey, err := syscall.UTF16PtrFromString(runKeyPath)
	if err != nil {
		return "", false, err
	}
	var key uintptr
	if ret, _, _ := regOpenKey.Call(
		uintptr(0x80000001),
		uintptr(unsafe.Pointer(subKey)),
		0,
		keyRead,
		uintptr(unsafe.Pointer(&key)),
	); ret != 0 {
		return "", false, nil // 键不存在 = 未启用
	}
	defer regClose.Call(key)
	name, _ := syscall.UTF16PtrFromString(valueName)
	buf := make([]uint16, 1024)
	var size uint32 = uint32(len(buf) * 2)
	ret, _, _ := regQuery.Call(
		key,
		uintptr(unsafe.Pointer(name)),
		0,
		0,
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&size)),
	)
	if ret == 2 { // ERROR_FILE_NOT_FOUND
		return "", false, nil
	}
	if ret != 0 {
		return "", false, fmt.Errorf("RegQueryValueExW failed: %d", ret)
	}
	value := syscall.UTF16ToString(buf)
	return strings.TrimSpace(value), value != "", nil
}

// ExePath 返回当前进程可执行文件路径（供 Apply 使用）。
func ExePath() (string, error) {
	return os.Executable()
}
