//go:build windows

package recorder

import (
	"testing"
	"time"
	"unsafe"
)

// 测量多次 start 的第一帧数据延迟，判断延迟是否每次录音都有
func TestLatencyPerSession(t *testing.T) {
	format := waveFormatEx{FormatTag: 1, Channels: 1, SamplesPerSec: 16000, AvgBytesPerSec: 32000, BlockAlign: 2, BitsPerSample: 16}

	var h uintptr
	waveInOpenProc.Call(uintptr(unsafe.Pointer(&h)), uintptr(0xFFFFFFFF), uintptr(unsafe.Pointer(&format)), 0, 0, 0)
	defer waveInClose.Call(h)

	measure := func(tag string) {
		buf := make([]byte, 16000*2*10)
		header := waveHeader{Data: &buf[0], BufferLength: uint32(len(buf))}
		waveInPrepare.Call(h, uintptr(unsafe.Pointer(&header)), unsafe.Sizeof(header))
		waveInAdd.Call(h, uintptr(unsafe.Pointer(&header)), unsafe.Sizeof(header))

		start := time.Now()
		waveInStart.Call(h)
		for time.Since(start) < 5*time.Second {
			if header.BytesRecorded > 0 {
				t.Logf("%s: 第一帧延迟 %v", tag, time.Since(start))
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(500 * time.Millisecond) // 让数据流一会儿
		waveInStop.Call(h)
		waveInReset.Call(h)
		deadline := time.Now().Add(500 * time.Millisecond)
		for (header.Flags&whdrDone) == 0 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		waveInUnprepare.Call(h, uintptr(unsafe.Pointer(&header)), unsafe.Sizeof(header))
	}

	measure("第1次录音(冷)")
	measure("第2次录音(同handle)")
	measure("第3次录音(同handle)")
}
