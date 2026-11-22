//go:build windows

package overlay

import (
	"context"
	"fmt"
	"log"
	"math"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const (
	wmDestroy       = 0x0002
	wmClose         = 0x0010
	wmTimer         = 0x0113
	wmApply         = 0x8001
	wmHitTest       = 0x0084
	wmMouseActivate = 0x0021

	wsPopup         = 0x80000000
	wsExLayered     = 0x00080000
	wsExNoActivate  = 0x08000000
	wsExToolWindow  = 0x00000080
	wsExTransparent = 0x00000020
	wsExTopmost     = 0x00000008
)

var (
	user32              = syscall.NewLazyDLL("user32.dll")
	gdi32               = syscall.NewLazyDLL("gdi32.dll")
	kernel32            = syscall.NewLazyDLL("kernel32.dll")
	shcore              = syscall.NewLazyDLL("shcore.dll")
	registerClass       = user32.NewProc("RegisterClassExW")
	unregisterClass     = user32.NewProc("UnregisterClassW")
	createWindow        = user32.NewProc("CreateWindowExW")
	defWindowProc       = user32.NewProc("DefWindowProcW")
	destroyWindow       = user32.NewProc("DestroyWindow")
	postMessage         = user32.NewProc("PostMessageW")
	getMessage          = user32.NewProc("GetMessageW")
	translateMessage    = user32.NewProc("TranslateMessage")
	dispatchMessage     = user32.NewProc("DispatchMessageW")
	postQuitMessage     = user32.NewProc("PostQuitMessage")
	setTimer            = user32.NewProc("SetTimer")
	killTimer           = user32.NewProc("KillTimer")
	showWindow          = user32.NewProc("ShowWindow")
	setWindowPos        = user32.NewProc("SetWindowPos")
	getForegroundWindow = user32.NewProc("GetForegroundWindow")
	monitorFromWindow   = user32.NewProc("MonitorFromWindow")
	getMonitorInfo      = user32.NewProc("GetMonitorInfoW")
	getDpiForMonitor    = shcore.NewProc("GetDpiForMonitor")
	setThreadDPI        = user32.NewProc("SetThreadDpiAwarenessContext")
	getModuleHandle     = kernel32.NewProc("GetModuleHandleW")
	createDC            = gdi32.NewProc("CreateCompatibleDC")
	deleteDC            = gdi32.NewProc("DeleteDC")
	createDIB           = gdi32.NewProc("CreateDIBSection")
	selectObject        = gdi32.NewProc("SelectObject")
	deleteObject        = gdi32.NewProc("DeleteObject")
	createFont          = gdi32.NewProc("CreateFontW")
	setTextColor        = gdi32.NewProc("SetTextColor")
	setBkMode           = gdi32.NewProc("SetBkMode")
	drawText            = user32.NewProc("DrawTextW")
	gdiFlush            = gdi32.NewProc("GdiFlush")
	updateLayered       = user32.NewProc("UpdateLayeredWindow")
	classCounter        atomic.Uint64
)

type point struct{ X, Y int32 }
type size struct{ W, H int32 }
type rect struct{ Left, Top, Right, Bottom int32 }
type monitorInfo struct {
	Size          uint32
	Monitor, Work rect
	Flags         uint32
}
type message struct {
	HWnd           uintptr
	Message        uint32
	WParam, LParam uintptr
	Time           uint32
	Point          point
	Private        uint32
}
type windowClass struct {
	Size, Style                        uint32
	WndProc                            uintptr
	ClsExtra, WndExtra                 int32
	Instance, Icon, Cursor, Background uintptr
	MenuName, ClassName                *uint16
	IconSmall                          uintptr
}
type bitmapInfo struct {
	Size                         uint32
	Width, Height                int32
	Planes, BitCount             uint16
	Compression, SizeImage       uint32
	XPelsPerMeter, YPelsPerMeter int32
	ClrUsed, ClrImportant        uint32
}
type blendFunction struct{ Op, Flags, Alpha, Format byte }

// Window 的桌面绘制仅在自己的消息线程执行；Show/Hide 可由录音线程调用。
type Window struct {
	mu        sync.Mutex
	hwnd      uintptr
	desired   bool
	requested time.Time
	cancel    context.CancelFunc
	done      chan struct{}
	level     func() float64

	visible  bool
	started  time.Time
	meter    meter
	scale    float64
	position point
	surface  surface
}

// Open 创建不激活、鼠标穿透的透明窗口，初始状态为隐藏。
func Open(parent context.Context, level func() float64) (*Window, error) {
	ctx, cancel := context.WithCancel(parent)
	w := &Window{cancel: cancel, done: make(chan struct{}), level: level}
	ready := make(chan error, 1)
	go w.run(ctx, ready)
	if err := <-ready; err != nil {
		cancel()
		<-w.done
		return nil, err
	}
	return w, nil
}

func (w *Window) Show() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.hwnd == 0 || w.desired {
		return
	}
	w.desired = true
	w.requested = time.Now()
	postMessage.Call(w.hwnd, wmApply, 0, 0)
}

func (w *Window) Hide() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.desired = false
	if w.hwnd != 0 {
		postMessage.Call(w.hwnd, wmApply, 0, 0)
	}
}

func (w *Window) Close() {
	w.cancel()
	<-w.done
}

func (w *Window) run(ctx context.Context, ready chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(w.done)
	// DPI 设置只影响本窗口线程，不改变录音、托盘或输入操作。
	if setThreadDPI.Find() == nil {
		old, _, _ := setThreadDPI.Call(^uintptr(3))
		if old != 0 {
			defer setThreadDPI.Call(old)
		}
	}
	instance, _, _ := getModuleHandle.Call(0)
	name, _ := syscall.UTF16PtrFromString(fmt.Sprintf("MimoVoiceRecordingOverlay%d", classCounter.Add(1)))
	wc := windowClass{Size: uint32(unsafe.Sizeof(windowClass{})), WndProc: syscall.NewCallback(w.windowProc), Instance: instance, ClassName: name}
	if atom, _, err := registerClass.Call(uintptr(unsafe.Pointer(&wc))); atom == 0 {
		ready <- fmt.Errorf("register recording overlay: %w", err)
		return
	}
	defer unregisterClass.Call(uintptr(unsafe.Pointer(name)), instance)
	hwnd, _, err := createWindow.Call(wsExLayered|wsExNoActivate|wsExToolWindow|wsExTransparent|wsExTopmost, uintptr(unsafe.Pointer(name)), 0, wsPopup, 0, 0, width, height, 0, 0, instance, 0)
	if hwnd == 0 {
		ready <- fmt.Errorf("create recording overlay: %w", err)
		return
	}
	defer w.surface.close()
	defer func() {
		w.mu.Lock()
		remaining := w.hwnd
		w.hwnd = 0
		w.mu.Unlock()
		if remaining != 0 {
			destroyWindow.Call(remaining)
		}
	}()
	w.mu.Lock()
	w.hwnd = hwnd
	w.mu.Unlock()
	ready <- nil
	go func() {
		select {
		case <-ctx.Done():
			w.mu.Lock()
			if w.hwnd != 0 {
				postMessage.Call(w.hwnd, wmClose, 0, 0)
			}
			w.mu.Unlock()
		case <-w.done:
		}
	}()
	var msg message
	for {
		result, _, err := getMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(result) <= 0 {
			if int32(result) == -1 {
				log.Printf("overlay message: %v", err)
			}
			return
		}
		translateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		dispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func (w *Window) windowProc(hwnd uintptr, msg uint32, wp, lp uintptr) uintptr {
	switch msg {
	case wmApply:
		w.apply(hwnd)
		return 0
	case wmTimer:
		if w.visible {
			level := 0.0
			if w.level != nil {
				level = w.level()
			}
			w.meter.push(level)
			if err := w.draw(hwnd); err != nil {
				log.Printf("overlay draw: %v", err)
				w.hide(hwnd)
			}
		}
		return 0
	case wmHitTest:
		return ^uintptr(0) // HTTRANSPARENT
	case wmMouseActivate:
		return 3 // MA_NOACTIVATE
	case wmClose:
		w.hide(hwnd)
		destroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		w.mu.Lock()
		w.hwnd = 0
		w.mu.Unlock()
		postQuitMessage.Call(0)
		return 0
	}
	r, _, _ := defWindowProc.Call(hwnd, uintptr(msg), wp, lp)
	return r
}

func (w *Window) apply(hwnd uintptr) {
	w.mu.Lock()
	desired, started := w.desired, w.requested
	w.mu.Unlock()
	if !desired {
		w.hide(hwnd)
		return
	}
	if w.visible && started.Equal(w.started) {
		return
	}
	w.started, w.meter = started, meter{}
	w.position, w.scale = placement()
	if err := w.draw(hwnd); err != nil {
		log.Printf("overlay show: %v", err)
		w.hide(hwnd)
		return
	}
	// HWND_TOPMOST + SWP_NOSIZE | SWP_NOMOVE | SWP_NOACTIVATE | SWP_SHOWWINDOW。
	if ok, _, err := setWindowPos.Call(hwnd, ^uintptr(0), 0, 0, 0, 0, 0x0053); ok == 0 {
		log.Printf("overlay position: %v", err)
		w.hide(hwnd)
		return
	}
	w.visible = true
	if id, _, err := setTimer.Call(hwnd, 1, 33, 0); id == 0 {
		log.Printf("overlay timer: %v", err)
		w.hide(hwnd)
	}
}

func (w *Window) hide(hwnd uintptr) {
	killTimer.Call(hwnd, 1)
	showWindow.Call(hwnd, 0)
	w.visible = false
}

func placement() (point, float64) {
	foreground, _, _ := getForegroundWindow.Call()
	monitor, _, _ := monitorFromWindow.Call(foreground, 2)
	info := monitorInfo{Size: uint32(unsafe.Sizeof(monitorInfo{}))}
	if ok, _, _ := getMonitorInfo.Call(monitor, uintptr(unsafe.Pointer(&info))); ok == 0 {
		info.Work = rect{Right: 1280, Bottom: 720}
	}
	dpiX, dpiY := uint32(96), uint32(96)
	if getDpiForMonitor.Find() == nil {
		getDpiForMonitor.Call(monitor, 0, uintptr(unsafe.Pointer(&dpiX)), uintptr(unsafe.Pointer(&dpiY)))
	}
	return layout(info.Work, float64(dpiX)/96)
}

func layout(work rect, scale float64) (point, float64) {
	available := float64(work.Right - work.Left)
	scale = math.Max(0.5, math.Min(scale, (available-16)/width))
	w, h := int32(math.Round(width*scale)), int32(math.Round(height*scale))
	return point{X: work.Left + (work.Right-work.Left-w)/2, Y: work.Bottom - h - int32(math.Round(16*scale))}, scale
}

type surface struct {
	dc, bitmap, oldBitmap, font, oldFont uintptr
	pixels                               []byte
	w, h                                 int
}

func (s *surface) close() {
	if s.dc != 0 {
		if s.oldFont != 0 {
			selectObject.Call(s.dc, s.oldFont)
		}
		if s.oldBitmap != 0 {
			selectObject.Call(s.dc, s.oldBitmap)
		}
	}
	if s.font != 0 {
		deleteObject.Call(s.font)
	}
	if s.bitmap != 0 {
		deleteObject.Call(s.bitmap)
	}
	if s.dc != 0 {
		deleteDC.Call(s.dc)
	}
	*s = surface{}
}

func (s *surface) ensure(w, h int, scale float64) error {
	if s.w == w && s.h == h {
		return nil
	}
	s.close()
	s.dc, _, _ = createDC.Call(0)
	if s.dc == 0 {
		return fmt.Errorf("create overlay drawing context")
	}
	info := bitmapInfo{Size: uint32(unsafe.Sizeof(bitmapInfo{})), Width: int32(w), Height: -int32(h), Planes: 1, BitCount: 32}
	var bits unsafe.Pointer
	s.bitmap, _, _ = createDIB.Call(s.dc, uintptr(unsafe.Pointer(&info)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if s.bitmap == 0 || bits == nil {
		s.close()
		return fmt.Errorf("create overlay bitmap")
	}
	s.oldBitmap, _, _ = selectObject.Call(s.dc, s.bitmap)
	face, _ := syscall.UTF16PtrFromString("Consolas")
	fontHeight := -int32(math.Round(20 * scale))
	s.font, _, _ = createFont.Call(uintptr(fontHeight), 0, 0, 0, 400, 0, 0, 0, 1, 0, 0, 4, 0, uintptr(unsafe.Pointer(face)))
	if s.font == 0 {
		s.close()
		return fmt.Errorf("create overlay timer font")
	}
	s.oldFont, _, _ = selectObject.Call(s.dc, s.font)
	s.pixels = unsafe.Slice((*byte)(bits), w*h*4)
	s.w, s.h = w, h
	return nil
}

func (w *Window) draw(hwnd uintptr) error {
	img := render(w.scale, w.meter.bars)
	s := &w.surface
	if err := s.ensure(img.Rect.Dx(), img.Rect.Dy(), w.scale); err != nil {
		return err
	}
	for i := 0; i < len(img.Pix); i += 4 {
		s.pixels[i], s.pixels[i+1], s.pixels[i+2], s.pixels[i+3] = img.Pix[i+2], img.Pix[i+1], img.Pix[i], img.Pix[i+3]
	}
	text, _ := syscall.UTF16PtrFromString(timerText(time.Since(w.started)))
	r := rect{Left: int32(306 * w.scale), Top: int32(13 * w.scale), Right: int32(378 * w.scale), Bottom: int32(61 * w.scale)}
	setTextColor.Call(s.dc, 0x00c6bfb6)
	setBkMode.Call(s.dc, 1)
	drawText.Call(s.dc, uintptr(unsafe.Pointer(text)), 5, uintptr(unsafe.Pointer(&r)), 0x0025)
	gdiFlush.Call()
	// GDI 不保留字形的 Alpha；计时区域位于完全不透明的胶囊内部。
	for y := r.Top; y < r.Bottom; y++ {
		for x := r.Left; x < r.Right; x++ {
			s.pixels[(int(y)*s.w+int(x))*4+3] = 255
		}
	}
	sz, origin := size{int32(s.w), int32(s.h)}, point{}
	blend := blendFunction{Alpha: 255, Format: 1}
	if ok, _, err := updateLayered.Call(hwnd, 0, uintptr(unsafe.Pointer(&w.position)), uintptr(unsafe.Pointer(&sz)), s.dc, uintptr(unsafe.Pointer(&origin)), 0, uintptr(unsafe.Pointer(&blend)), 2); ok == 0 {
		return fmt.Errorf("update overlay: %w", err)
	}
	return nil
}
