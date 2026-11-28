//go:build windows

// Package singleinstance 保证每个 Windows 用户只有一个实例：
// 基于用户 SID 命名的 mutex 检测重复启动，并通过窗口消息唤醒现有实例。
package singleinstance

import (
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"syscall"
	"time"
	"unsafe"
)

var (
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	advapi32 = syscall.NewLazyDLL("advapi32.dll")
	user32   = syscall.NewLazyDLL("user32.dll")

	createMutex      = kernel32.NewProc("CreateMutexW")
	closeHandle      = kernel32.NewProc("CloseHandle")
	openProcessToken = advapi32.NewProc("OpenProcessToken")
	getTokenInfo     = advapi32.NewProc("GetTokenInformation")
	sidToString      = advapi32.NewProc("ConvertSidToStringSidW")
	localFree        = kernel32.NewProc("LocalFree")
	getCurrentProc   = kernel32.NewProc("GetCurrentProcess")
	findWindow       = user32.NewProc("FindWindowW")
	postMessage      = user32.NewProc("PostMessageW")

	// ErrAlreadyRunning 表示已有实例在运行。
	ErrAlreadyRunning = errors.New("another instance is already running")
)

const (
	tokenQuery         = 0x0008
	tokenUserInfo      = 1 // TokenUser
	errorAlreadyExists = 183
)

type sidAndAttributes struct {
	SID        *byte
	Attributes uint32
}

type tokenUser struct {
	User sidAndAttributes
}

// Instance 持有用户范围的命名 mutex。
type Instance struct {
	handle uintptr
	name   string
}

// Acquire 创建/打开用户范围 mutex；若已存在则返回 ErrAlreadyRunning。
func Acquire() (*Instance, error) {
	key, err := userKey()
	if err != nil {
		return nil, err
	}
	// 沿用实例标识，与已安装的旧版共用重复启动检测。
	name, err := syscall.UTF16PtrFromString("MimoVoice.SingleInstance." + key)
	if err != nil {
		return nil, err
	}
	handle, _, errno := createMutex.Call(0, 0, uintptr(unsafe.Pointer(name)))
	if handle == 0 {
		return nil, fmt.Errorf("CreateMutexW failed: %w", errno)
	}
	inst := &Instance{handle: handle, name: "MimoVoice.SingleInstance." + key}
	if ee, ok := errno.(syscall.Errno); ok && ee == errorAlreadyExists {
		return inst, ErrAlreadyRunning
	}
	return inst, nil
}

// Release 释放 mutex。
func (i *Instance) Release() {
	if i != nil && i.handle != 0 {
		closeHandle.Call(i.handle)
		i.handle = 0
	}
}

// userKey 返回用户唯一标识（优先 SID，失败时回退为 USERPROFILE 的哈希）。
func userKey() (string, error) {
	if sid, err := currentUserSID(); err == nil && sid != "" {
		return "S-" + sid, nil
	}
	home := os.Getenv("USERPROFILE")
	if home == "" {
		home = os.Getenv("USERNAME")
	}
	if home == "" {
		return "", errors.New("cannot determine user identity")
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(home))
	return fmt.Sprintf("H-%x", h.Sum64()), nil
}

// currentUserSID 通过进程令牌获取当前用户的 SID 字符串（如 S-1-5-21-...）。
func currentUserSID() (string, error) {
	proc, _, _ := getCurrentProc.Call()
	var token uintptr
	if ret, _, _ := openProcessToken.Call(proc, tokenQuery, uintptr(unsafe.Pointer(&token))); ret == 0 {
		return "", errors.New("OpenProcessToken failed")
	}
	defer closeHandle.Call(token)

	var needed uint32
	ret, _, _ := getTokenInfo.Call(token, tokenUserInfo, 0, 0, uintptr(unsafe.Pointer(&needed)))
	if ret == 0 && syscall.GetLastError() != syscall.ERROR_INSUFFICIENT_BUFFER {
		return "", errors.New("GetTokenInformation size query failed")
	}
	buf := make([]byte, needed)
	if ret, _, _ := getTokenInfo.Call(token, tokenUserInfo, uintptr(unsafe.Pointer(&buf[0])), uintptr(needed), uintptr(unsafe.Pointer(&needed))); ret == 0 {
		return "", errors.New("GetTokenInformation failed")
	}
	tu := (*tokenUser)(unsafe.Pointer(&buf[0]))
	var strPtr uintptr
	if ret, _, _ := sidToString.Call(uintptr(unsafe.Pointer(tu.User.SID)), uintptr(unsafe.Pointer(&strPtr))); ret == 0 {
		return "", errors.New("ConvertSidToStringSid failed")
	}
	defer localFree.Call(strPtr)
	sid := syscall.UTF16ToString(unsafe.Slice((*uint16)(unsafe.Pointer(strPtr)), 128))
	// 去掉 "S-" 前缀，避免与回退键冲突时歧义
	sid = trimSIDPrefix(sid)
	return sid, nil
}

func trimSIDPrefix(s string) string {
	if len(s) > 2 && s[0] == 'S' && s[1] == '-' {
		return s[2:]
	}
	return s
}

// WakeExisting 通过窗口消息通知已在运行的实例（打开设置页）。
// 重试最多 3 秒，避免与现有实例窗口创建竞态。
func WakeExisting(className string, wakeMessage uint32) bool {
	name, err := syscall.UTF16PtrFromString(className)
	if err != nil {
		return false
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		hwnd, _, _ := findWindow.Call(uintptr(unsafe.Pointer(name)), 0)
		if hwnd != 0 {
			ret, _, _ := postMessage.Call(hwnd, uintptr(wakeMessage), 0, 0)
			return ret != 0
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}
