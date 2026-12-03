//go:build windows

package tray

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"suiyan/brand"
)

const (
	wmDestroy      = 0x0002
	wmCommand      = 0x0111
	wmApp          = 0x8000
	wmTray         = wmApp + 1
	wmWake         = wmApp + 2 // 第二实例唤醒：打开设置
	wmFlushStatus  = wmApp + 3 // 状态刷新（消息线程串行执行）
	wmLButtonUp    = 0x0202
	wmRButtonUp    = 0x0205
	wmNull         = 0x0000
	nimAdd         = 0x00000000
	nimModify      = 0x00000001
	nimDelete      = 0x00000002
	nifMessage     = 0x00000001
	nifIcon        = 0x00000002
	nifTip         = 0x00000004
	mfString       = 0x00000000
	mfSeparator    = 0x00000800
	tpmRightButton = 0x0002
	tpmReturnCmd   = 0x0100
	cmdSettings    = 1001
	cmdExit        = 1002
	smCXSmallIcon  = 49
	smCYSmallIcon  = 50
)

// WindowClassName 供 singleinstance 查找现有实例窗口。
// 窗口类名保持稳定，供不同版本之间唤醒已有实例。
const WindowClassName = "MimoVoiceTrayWindow"

// WakeMessage 供 singleinstance 发送唤醒消息。
const WakeMessage = wmWake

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
type wndClassEx struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   uintptr
	Icon       uintptr
	Cursor     uintptr
	Background uintptr
	MenuName   *uint16
	ClassName  *uint16
	IconSmall  uintptr
}
type notifyIconData struct {
	Size             uint32
	Wnd              uintptr
	ID               uint32
	Flags            uint32
	CallbackMessage  uint32
	Icon             uintptr
	Tip              [128]uint16
	State            uint32
	StateMask        uint32
	Info             [256]uint16
	TimeoutOrVersion uint32
	InfoTitle        [64]uint16
	InfoFlags        uint32
	GUIDItem         [16]byte
	BalloonIcon      uintptr
}

var (
	user32              = syscall.NewLazyDLL("user32.dll")
	shell32             = syscall.NewLazyDLL("shell32.dll")
	kernel32            = syscall.NewLazyDLL("kernel32.dll")
	registerClass       = user32.NewProc("RegisterClassExW")
	createWindow        = user32.NewProc("CreateWindowExW")
	defWindowProc       = user32.NewProc("DefWindowProcW")
	destroyWindow       = user32.NewProc("DestroyWindow")
	postQuitMessage     = user32.NewProc("PostQuitMessage")
	postMessage         = user32.NewProc("PostMessageW")
	getMessage          = user32.NewProc("GetMessageW")
	translateMessage    = user32.NewProc("TranslateMessage")
	dispatchMessage     = user32.NewProc("DispatchMessageW")
	createIcon          = user32.NewProc("CreateIconFromResourceEx")
	destroyIcon         = user32.NewProc("DestroyIcon")
	getSystemMetrics    = user32.NewProc("GetSystemMetrics")
	createPopupMenu     = user32.NewProc("CreatePopupMenu")
	appendMenu          = user32.NewProc("AppendMenuW")
	trackPopupMenu      = user32.NewProc("TrackPopupMenu")
	destroyMenu         = user32.NewProc("DestroyMenu")
	getCursorPos        = user32.NewProc("GetCursorPos")
	setForegroundWindow = user32.NewProc("SetForegroundWindow")
	shellNotifyIcon     = shell32.NewProc("Shell_NotifyIconW")
	getModuleHandle     = kernel32.NewProc("GetModuleHandleW")
)

// Tray 托盘图标。所有 Shell_NotifyIcon/nid 操作只在消息线程（Run/windowProc）执行；
// SetStatus 可被任意 goroutine 调用，仅写入受锁保护的缓冲并投递 wmFlushStatus。
type Tray struct {
	mu          sync.Mutex
	statusBuf   [128]uint16
	statusDirty bool

	settings func()
	cancel   context.CancelFunc
	hwnd     uintptr
	nid      notifyIconData
}

func New(settings func(), cancel context.CancelFunc) *Tray {
	return &Tray{settings: settings, cancel: cancel}
}

// SetStatus 更新托盘提示文本（线程安全，延迟到消息线程生效）。
func (t *Tray) SetStatus(status string) {
	t.mu.Lock()
	setUTF16(t.statusBuf[:], "随言 Suiyan - "+status)
	t.statusDirty = true
	hwnd := t.hwnd
	t.mu.Unlock()
	if hwnd != 0 {
		postMessage.Call(hwnd, wmFlushStatus, 0, 0)
	}
}

// flushStatus 在消息线程上把待定状态写入 nid 并更新托盘。
func (t *Tray) flushStatus() {
	t.mu.Lock()
	if !t.statusDirty {
		t.mu.Unlock()
		return
	}
	copy(t.nid.Tip[:], t.statusBuf[:])
	t.statusDirty = false
	t.mu.Unlock()
	shellNotifyIcon.Call(nimModify, uintptr(unsafe.Pointer(&t.nid)))
}

func (t *Tray) Run(ctx context.Context) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	instance, _, _ := getModuleHandle.Call(0)
	className, _ := syscall.UTF16PtrFromString(WindowClassName)
	windowName, _ := syscall.UTF16PtrFromString("随言 Suiyan")
	icon, err := loadBrandIcon()
	if err != nil {
		return err
	}
	defer destroyIcon.Call(icon)
	wndProc := syscall.NewCallback(t.windowProc)
	wc := wndClassEx{Size: uint32(unsafe.Sizeof(wndClassEx{})), WndProc: wndProc, Instance: instance, ClassName: className, Icon: icon, IconSmall: icon}
	if atom, _, err := registerClass.Call(uintptr(unsafe.Pointer(&wc))); atom == 0 {
		return fmt.Errorf("RegisterClassEx failed: %w", err)
	}
	hwnd, _, err := createWindow.Call(0, uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(windowName)), 0, 0, 0, 0, 0, 0, 0, instance, 0)
	if hwnd == 0 {
		return fmt.Errorf("CreateWindowEx failed: %w", err)
	}
	t.mu.Lock()
	t.hwnd = hwnd
	t.mu.Unlock()
	t.nid = notifyIconData{Size: uint32(unsafe.Sizeof(notifyIconData{})), Wnd: hwnd, ID: 1, Flags: nifMessage | nifIcon | nifTip, CallbackMessage: wmTray, Icon: icon}
	setUTF16(t.nid.Tip[:], "随言 Suiyan - 启动中")
	if ok, _, err := shellNotifyIcon.Call(nimAdd, uintptr(unsafe.Pointer(&t.nid))); ok == 0 {
		return fmt.Errorf("Shell_NotifyIcon add failed: %w", err)
	}
	defer shellNotifyIcon.Call(nimDelete, uintptr(unsafe.Pointer(&t.nid)))

	// done 在 Run 返回时关闭，让 ctx 监听协程退出
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			postMessage.Call(hwnd, wmDestroy, 0, 0)
		case <-done:
		}
	}()
	defer close(done)

	// 立即应用窗口创建前已设置的初始状态
	t.flushStatus()

	var m msg
	for {
		ret, _, getErr := getMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) == -1 {
			return fmt.Errorf("GetMessage failed: %w", getErr)
		}
		if ret == 0 {
			return nil
		}
		translateMessage.Call(uintptr(unsafe.Pointer(&m)))
		dispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func loadBrandIcon() (uintptr, error) {
	width, _, _ := getSystemMetrics.Call(smCXSmallIcon)
	height, _, _ := getSystemMetrics.Call(smCYSmallIcon)
	if width == 0 || height == 0 {
		width, height = 16, 16
	}
	data, err := brand.IconImage(int(width))
	if err != nil {
		return 0, err
	}
	icon, _, callErr := createIcon.Call(uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)), 1, 0x00030000, width, height, 0)
	runtime.KeepAlive(data)
	if icon == 0 {
		return 0, fmt.Errorf("CreateIconFromResourceEx failed: %w", callErr)
	}
	return icon, nil
}

func (t *Tray) windowProc(hwnd uintptr, message uint32, wParam, lParam uintptr) uintptr {
	switch message {
	case wmTray:
		if lParam == wmLButtonUp || lParam == wmRButtonUp {
			t.showMenu(hwnd)
		}
		return 0
	case wmCommand:
		switch uint16(wParam) {
		case cmdSettings:
			go t.settings()
		case cmdExit:
			t.cancel()
			destroyWindow.Call(hwnd)
		}
		return 0
	case wmFlushStatus:
		t.flushStatus()
		return 0
	case wmWake:
		go t.settings()
		return 0
	case wmDestroy:
		postQuitMessage.Call(0)
		return 0
	}
	ret, _, _ := defWindowProc.Call(hwnd, uintptr(message), wParam, lParam)
	return ret
}

func (t *Tray) showMenu(hwnd uintptr) {
	menu, _, _ := createPopupMenu.Call()
	if menu == 0 {
		return
	}
	defer destroyMenu.Call(menu)
	settings, _ := syscall.UTF16PtrFromString("设置")
	exit, _ := syscall.UTF16PtrFromString("退出")
	appendMenu.Call(menu, mfString, cmdSettings, uintptr(unsafe.Pointer(settings)))
	appendMenu.Call(menu, mfSeparator, 0, 0)
	appendMenu.Call(menu, mfString, cmdExit, uintptr(unsafe.Pointer(exit)))
	var p point
	getCursorPos.Call(uintptr(unsafe.Pointer(&p)))
	setForegroundWindow.Call(hwnd)
	cmd, _, _ := trackPopupMenu.Call(menu, tpmRightButton|tpmReturnCmd, uintptr(p.X), uintptr(p.Y), 0, hwnd, 0)
	if cmd != 0 {
		postMessage.Call(hwnd, wmCommand, cmd, 0)
	}
	postMessage.Call(hwnd, wmNull, 0, 0)
}

func setUTF16(dst []uint16, value string) {
	for i := range dst {
		dst[i] = 0
	}
	src, _ := syscall.UTF16FromString(value)
	if len(src) > len(dst) {
		src = src[:len(dst)]
	}
	copy(dst, src)
}
