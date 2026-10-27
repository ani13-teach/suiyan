//go:build windows

package recorder

import (
	"testing"
	"time"
	"unsafe"
)

// 验证：启动时先跑一次 Start→Stop 预热管线，之后首次真实录音是否无延迟
func TestPrimePipeline(t *testing.T) {
	format := waveFormatEx{FormatTag: 1, Channels: 1, SamplesPerSec: 16000, AvgBytesPerSec: 32000, BlockAlign: 2, BitsPerSample: 16}

	var h uintptr
	waveInOpenProc.Call(uintptr(unsafe.Pointer(&h)), uintptr(0xFFFFFFFF), uintptr(unsafe.Pointer(&format)), 0, 0, 0)
	defer waveInClose.Call(h)

	// 预热：open 后立刻 start，跑 ~0.5s 丢弃，再 stop
	buf := make([]byte, 16000*2*10)
	header := waveHeader{Data: &buf[0], BufferLength: uint32(len(buf))}
	waveInPrepare.Call(h, uintptr(unsafe.Pointer(&header)), unsafe.Sizeof(header))
	waveInAdd.Call(h, uintptr(unsafe.Pointer(&header)), unsafe.Sizeof(header))
	t0 := time.Now()
	waveInStart.Call(h)
	for time.Since(t0) < 5*time.Second {
		if header.BytesRecorded > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Logf("预热: 第一帧延迟 %v", time.Since(t0))
	time.Sleep(300 * time.Millisecond)
	waveInStop.Call(h)
	waveInReset.Call(h)
	deadline := time.Now().Add(500 * time.Millisecond)
	for (header.Flags&whdrDone) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	waveInUnprepare.Call(h, uintptr(unsafe.Pointer(&header)), unsafe.Sizeof(header))

	// 真实录音：同一 handle 上 start
	buf2 := make([]byte, 16000*2*10)
	header2 := waveHeader{Data: &buf2[0], BufferLength: uint32(len(buf2))}
	waveInPrepare.Call(h, uintptr(unsafe.Pointer(&header2)), unsafe.Sizeof(header2))
	waveInAdd.Call(h, uintptr(unsafe.Pointer(&header2)), unsafe.Sizeof(header2))
	start := time.Now()
	waveInStart.Call(h)
	for time.Since(start) < 5*time.Second {
		if header2.BytesRecorded > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Logf("预热后真实录音: 第一帧延迟 %v", time.Since(start))
	waveInStop.Call(h)
	waveInReset.Call(h)
	waveInUnprepare.Call(h, uintptr(unsafe.Pointer(&header2)), unsafe.Sizeof(header2))
}
