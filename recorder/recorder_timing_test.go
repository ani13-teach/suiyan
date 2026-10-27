//go:build windows

package recorder

import (
	"testing"
	"time"
	"unsafe"
)

func TestDeviceOpenTiming(t *testing.T) {
	format := waveFormatEx{FormatTag: 1, Channels: 1, SamplesPerSec: 16000, AvgBytesPerSec: 32000, BlockAlign: 2, BitsPerSample: 16}

	// 第一次打开（冷启动）
	start := time.Now()
	var h1 uintptr
	ret, _, _ := waveInOpenProc.Call(uintptr(unsafe.Pointer(&h1)), uintptr(0xFFFFFFFF), uintptr(unsafe.Pointer(&format)), 0, 0, 0)
	t.Logf("waveInOpen #1 (cold): ret=%d elapsed=%v", ret, time.Since(start))
	if ret != 0 {
		t.Fatalf("waveInOpen failed: %d", ret)
	}

	// 第一次 waveInStart
	buf := make([]byte, 16000*2*10)
	header := waveHeader{Data: &buf[0], BufferLength: uint32(len(buf))}
	waveInPrepare.Call(h1, uintptr(unsafe.Pointer(&header)), unsafe.Sizeof(header))
	waveInAdd.Call(h1, uintptr(unsafe.Pointer(&header)), unsafe.Sizeof(header))
	start = time.Now()
	waveInStart.Call(h1)
	t.Logf("waveInStart #1 elapsed=%v", time.Since(start))

	time.Sleep(2 * time.Second)
	waveInStop.Call(h1)
	waveInReset.Call(h1)
	t.Logf("bytes recorded after 2s sleep: %d (expect ~64000)", header.BytesRecorded)
	waveInUnprepare.Call(h1, uintptr(unsafe.Pointer(&header)), unsafe.Sizeof(header))
	waveInClose.Call(h1)

	// 第二次打开（设备热后）
	start = time.Now()
	var h2 uintptr
	waveInOpenProc.Call(uintptr(unsafe.Pointer(&h2)), uintptr(0xFFFFFFFF), uintptr(unsafe.Pointer(&format)), 0, 0, 0)
	t.Logf("waveInOpen #2 (warm): elapsed=%v", time.Since(start))
	waveInClose.Call(h2)
}
