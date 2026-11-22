//go:build windows

package overlay

import (
	"context"
	"image"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
)

var (
	sendMessage     = user32.NewProc("SendMessageW")
	isWindowVisible = user32.NewProc("IsWindowVisible")
	isWindow        = user32.NewProc("IsWindow")
	getWindowLong   = user32.NewProc("GetWindowLongPtrW")
	getWindowRect   = user32.NewProc("GetWindowRect")
)

func windowHandle(w *Window) uintptr {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.hwnd
}

func flushWindow(hwnd uintptr) { sendMessage.Call(hwnd, wmApply, 0, 0) }

func TestWindowLifecycle(t *testing.T) {
	var samples atomic.Int32
	start := time.Now()
	w, err := Open(context.Background(), func() float64 {
		samples.Add(1)
		return 0.015 + 0.08*(1+math.Sin(time.Since(start).Seconds()*12))/2
	})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	hwnd := windowHandle(w)
	if visible, _, _ := isWindowVisible.Call(hwnd); visible != 0 {
		t.Fatal("overlay should start hidden")
	}
	foreground, _, _ := getForegroundWindow.Call()
	w.Show()
	flushWindow(hwnd)
	if visible, _, _ := isWindowVisible.Call(hwnd); visible == 0 {
		t.Fatal("recording overlay not shown")
	}
	if after, _, _ := getForegroundWindow.Call(); after != foreground {
		t.Fatal("overlay stole input focus")
	}
	style, _, _ := getWindowLong.Call(hwnd, ^uintptr(19)) // GWL_EXSTYLE = -20
	for _, flag := range []uintptr{wsExLayered, wsExNoActivate, wsExToolWindow, wsExTransparent, 0x8} {
		if style&flag == 0 {
			t.Errorf("missing overlay style: %#x", flag)
		}
	}
	if hit, _, _ := sendMessage.Call(hwnd, wmHitTest, 0, 0); hit != ^uintptr(0) {
		t.Fatal("overlay intercepts mouse input")
	}
	var bounds rect
	if ok, _, _ := getWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&bounds))); ok == 0 || bounds.Right <= bounds.Left {
		t.Fatal("invalid window bounds")
	}
	time.Sleep(150 * time.Millisecond)
	if samples.Load() == 0 {
		t.Fatal("audio meter is not being updated")
	}
	if path := os.Getenv("MIMO_OVERLAY_SCREENSHOT"); path != "" {
		time.Sleep(time.Second)
		captureWindow(t, hwnd, path)
	}
	w.Hide()
	flushWindow(hwnd)
	if visible, _, _ := isWindowVisible.Call(hwnd); visible != 0 {
		t.Fatal("overlay remains visible after recording stops")
	}
	before := samples.Load()
	time.Sleep(100 * time.Millisecond)
	if samples.Load() != before {
		t.Fatal("hidden overlay keeps reading microphone levels")
	}
	for i := 0; i < 10; i++ {
		w.Show()
		w.Hide()
		w.Show()
		flushWindow(hwnd)
		if visible, _, _ := isWindowVisible.Call(hwnd); visible == 0 {
			t.Fatal("rapid restart lost recording state")
		}
		w.Hide()
		flushWindow(hwnd)
	}
	w.Close()
	w.Show()
	w.Hide()
	w.Close()
	if exists, _, _ := isWindow.Call(hwnd); exists != 0 {
		t.Fatal("window remains after close")
	}
}

func TestWindowConcurrentShowHide(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	w, err := Open(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				w.Show()
				w.Hide()
			}
		}()
	}
	wg.Wait()
	w.Show()
	flushWindow(windowHandle(w))
	cancel()
	select {
	case <-w.done:
	case <-time.After(3 * time.Second):
		t.Fatal("overlay shutdown timed out")
	}
}

func TestLayoutMultipleMonitorsAndDPI(t *testing.T) {
	for _, work := range []rect{{0, 0, 1920, 1040}, {-1920, 0, 0, 1040}, {1920, -400, 4480, 1000}, {0, 0, 320, 440}} {
		for _, requested := range []float64{1, 1.25, 1.5, 2} {
			p, scale := layout(work, requested)
			w, h := int32(math.Round(width*scale)), int32(math.Round(height*scale))
			if p.X < work.Left || p.X+w > work.Right || p.Y < work.Top || p.Y+h > work.Bottom {
				t.Fatalf("overlay outside work area: work=%v pos=%v scale=%v", work, p, scale)
			}
			if delta := (p.X - work.Left) - (work.Right - p.X - w); delta < -1 || delta > 1 {
				t.Fatal("overlay not horizontally centered")
			}
		}
	}
}

// captureWindow 仅保存悬浮条所在矩形，供人工核对真实桌面绘制效果。
func captureWindow(t *testing.T, hwnd uintptr, path string) {
	t.Helper()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if setThreadDPI.Find() == nil {
		old, _, _ := setThreadDPI.Call(^uintptr(3))
		if old != 0 {
			defer setThreadDPI.Call(old)
		}
	}
	var bounds rect
	getWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&bounds)))
	var target surface
	if err := target.ensure(int(bounds.Right-bounds.Left), int(bounds.Bottom-bounds.Top), 1); err != nil {
		t.Fatal(err)
	}
	defer target.close()
	screen, _, _ := user32.NewProc("GetDC").Call(0)
	defer user32.NewProc("ReleaseDC").Call(0, screen)
	if ok, _, err := gdi32.NewProc("BitBlt").Call(target.dc, 0, 0, uintptr(target.w), uintptr(target.h), screen, uintptr(bounds.Left), uintptr(bounds.Top), 0x40cc0020); ok == 0 {
		t.Fatal(err)
	}
	gdiFlush.Call()
	img := image.NewRGBA(image.Rect(0, 0, target.w, target.h))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = target.pixels[i+2], target.pixels[i+1], target.pixels[i], 255
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}
