//go:build windows

package hook

import (
	"context"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"
)

const (
	whKeyboardLL = 13
	wmKeyDown    = 0x0100
	wmKeyUp      = 0x0101
	wmSysKeyDown = 0x0104
	wmSysKeyUp   = 0x0105
	wmQuit       = 0x0012
	vkRMenu      = 0xA5
)

type Event struct {
	Down bool
}

type kbdllhookstruct struct {
	VKCode    uint32
	ScanCode  uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

type point struct{ X, Y int32 }
type msg struct {
	HWnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Point   point
	Private uint32
}

var (
	user32       = syscall.NewLazyDLL("user32.dll")
	kernel32     = syscall.NewLazyDLL("kernel32.dll")
	setHook      = user32.NewProc("SetWindowsHookExW")
	callNextHook = user32.NewProc("CallNextHookEx")
	unhook       = user32.NewProc("UnhookWindowsHookEx")
	getMessage   = user32.NewProc("GetMessageW")
	translate    = user32.NewProc("TranslateMessage")
	dispatch     = user32.NewProc("DispatchMessageW")
	postThread   = user32.NewProc("PostThreadMessageW")
	getCurrentID = kernel32.NewProc("GetCurrentThreadId")
)

func Run(ctx context.Context, events chan<- Event) error {
	// WH_KEYBOARD_LL 钩子要求：安装钩子的线程和消息循环必须在同一条 OS 线程上。
	// Go 协程会在两次 syscall 间被调度到别的线程，必须锁住当前线程。
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	threadID, _, _ := getCurrentID.Call()
	gate := newHoldGate(holdActivationDelay)
	var hookHandle uintptr
	callback := syscall.NewCallback(func(code int, wParam uintptr, lParam uintptr) uintptr {
		if code >= 0 && lParam != 0 {
			key := (*kbdllhookstruct)(unsafe.Pointer(lParam))
			if key.VKCode == vkRMenu {
				switch wParam {
				case wmKeyDown, wmSysKeyDown:
					gate.press(ctx, events)
				case wmKeyUp, wmSysKeyUp:
					gate.release(events)
				default:
					return callNext(hookHandle, code, wParam, lParam)
				}
				return 1 // 吞掉按键，不让应用收到
			}
		}
		return callNext(hookHandle, code, wParam, lParam)
	})
	hookHandle, _, err := setHook.Call(whKeyboardLL, callback, 0, 0)
	if hookHandle == 0 {
		return fmt.Errorf("SetWindowsHookEx failed: %w", err)
	}
	defer unhook.Call(hookHandle)

	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			postThread.Call(threadID, wmQuit, 0, 0) // 唤醒消息循环退出
		case <-done:
		}
	}()
	defer close(done)

	var m msg
	for {
		ret, _, getErr := getMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) == -1 {
			return fmt.Errorf("GetMessage failed: %w", getErr)
		}
		if ret == 0 {
			return nil
		}
		translate.Call(uintptr(unsafe.Pointer(&m)))
		dispatch.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func callNext(hook uintptr, code int, wParam, lParam uintptr) uintptr {
	ret, _, _ := callNextHook.Call(hook, uintptr(code), wParam, lParam)
	return ret
}
