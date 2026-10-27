//go:build windows

package recorder

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"time"
	"unsafe"
)

const (
	waveFormatPCM = 1
	whdrDone      = 0x00000001
	waveMapper    = 0xFFFFFFFF
)

type waveFormatEx struct {
	FormatTag      uint16
	Channels       uint16
	SamplesPerSec  uint32
	AvgBytesPerSec uint32
	BlockAlign     uint16
	BitsPerSample  uint16
	Size           uint16
}

type waveHeader struct {
	Data          *byte
	BufferLength  uint32
	BytesRecorded uint32
	User          uintptr
	Flags         uint32
	Loops         uint32
	Next          *waveHeader
	Reserved      uintptr
}

var (
	winmm           = syscall.NewLazyDLL("winmm.dll")
	waveInOpenProc  = winmm.NewProc("waveInOpen")
	waveInPrepare   = winmm.NewProc("waveInPrepareHeader")
	waveInUnprepare = winmm.NewProc("waveInUnprepareHeader")
	waveInAdd       = winmm.NewProc("waveInAddBuffer")
	waveInStart     = winmm.NewProc("waveInStart")
	waveInStop      = winmm.NewProc("waveInStop")
	waveInReset     = winmm.NewProc("waveInReset")
	waveInClose     = winmm.NewProc("waveInClose")
)

// winmmEngine 基于 WinMM (waveIn) 常驻采集（WASAPI 不可用时的回退后端）。
// 使用 8 × 50ms 循环缓冲 + WHDR_DONE 驱动轮询，持续把 PCM16 mono 写入 ring；
// 每个驱动完成的缓冲段只在 WHDR_DONE 后消费一次（不提前读、不重复复制），
// 约 50ms 采集延迟；无回调线程、无同步 Start 阻塞，设备保持常热，
// Start/Stop 只做区间标记。
//
// header 在初始化时 Prepare 一次后长期复用：循环中不手动改 Flags（
// WHDR_DONE/WHDR_INQUEUE 由驱动维护），也不做每轮 Unprepare/Prepare；
// 消费完一段后仅清零 BytesRecorded 并直接 waveInAddBuffer 重新入队。
// 退出时先 Stop+Reset（驱动收回全部挂起缓冲并置 WHDR_DONE），再对所有
// 已预备 header 统一 Unprepare（API 要求在驱动用完缓冲后才能 Unprepare）。
type winmmEngine struct{}

// 引擎工厂（测试可替换）
var newWinMMEngine = func() captureEngine { return &winmmEngine{} }

func (e *winmmEngine) name() string { return "winmm" }

const (
	// 8 × 50ms 循环缓冲：约 50ms 采集延迟（250ms 时代的 1/5），
	// 总缓冲 400ms，仍远高于轮询周期（15ms）与停滞判定（3s）所需余量。
	winmmBufCount     = 8
	winmmBufMillis    = 50
	winmmPollInterval = 15 * time.Millisecond
	winmmStallTimeout = 3 * time.Second
)

// closeWinMMDevice 释放设备：Stop → Reset → 对所有已预备 header 统一 Unprepare。
// Reset 后驱动已把全部挂起缓冲标为 WHDR_DONE 并交还应用，此时 Unprepare 才符合
// API 约束（不得在缓冲仍在队列时 Unprepare）。始终尝试完成全部清理步骤，
// 返回首个非零返回码对应的错误；全部成功返回 nil。
func closeWinMMDevice(handle uintptr, headers []waveHeader, prepared int) error {
	var first error
	if ret, _, _ := waveInStop.Call(handle); ret != 0 && first == nil {
		first = fmt.Errorf("waveInStop failed: %d", ret)
	}
	if ret, _, _ := waveInReset.Call(handle); ret != 0 && first == nil {
		first = fmt.Errorf("waveInReset failed: %d", ret)
	}
	for i := 0; i < prepared; i++ {
		if ret, _, _ := waveInUnprepare.Call(handle, uintptr(unsafe.Pointer(&headers[i])), unsafe.Sizeof(headers[i])); ret != 0 && first == nil {
			first = fmt.Errorf("waveInUnprepareHeader(%d) failed: %d", i, ret)
		}
	}
	return first
}

func (e *winmmEngine) run(ctx context.Context, ring *Ring) (retErr error) {
	format := waveFormatEx{
		FormatTag:      waveFormatPCM,
		Channels:       1,
		SamplesPerSec:  TargetSampleRate,
		AvgBytesPerSec: TargetSampleRate * TargetChannels * TargetBits / 8,
		BlockAlign:     TargetChannels * TargetBits / 8,
		BitsPerSample:  TargetBits,
	}
	var handle uintptr
	if ret, _, _ := waveInOpenProc.Call(
		uintptr(unsafe.Pointer(&handle)),
		waveMapper,
		uintptr(unsafe.Pointer(&format)),
		0, 0, 0,
	); ret != 0 {
		return fmt.Errorf("waveInOpen failed: %d", ret)
	}
	defer waveInClose.Call(handle)

	bufLen := TargetSampleRate * TargetBits / 8 * winmmBufMillis / 1000
	bufs := make([][]byte, winmmBufCount)
	headers := make([]waveHeader, winmmBufCount)
	for i := range bufs {
		bufs[i] = make([]byte, bufLen)
		headers[i] = waveHeader{Data: &bufs[i][0], BufferLength: uint32(bufLen)}
	}
	prepared := 0
	defer func() {
		// 统一收尾：Stop → Reset（驱动收回全部挂起缓冲并置 WHDR_DONE）→
		// 对所有已预备 header 一次性 Unprepare。Unprepare 必须在驱动用完
		// 缓冲之后，因此要先 Reset 交还缓冲；清理错误并入返回值供 supervisor 记录。
		if cerr := closeWinMMDevice(handle, headers, prepared); cerr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("winmm cleanup: %w", cerr))
		}
	}()
	defer waveInClose.Call(handle)

	for i := 0; i < winmmBufCount; i++ {
		if ret, _, _ := waveInPrepare.Call(handle, uintptr(unsafe.Pointer(&headers[i])), unsafe.Sizeof(headers[i])); ret != 0 {
			return fmt.Errorf("waveInPrepareHeader(%d) failed: %d", i, ret)
		}
		prepared++
		if ret, _, _ := waveInAdd.Call(handle, uintptr(unsafe.Pointer(&headers[i])), unsafe.Sizeof(headers[i])); ret != 0 {
			return fmt.Errorf("waveInAddBuffer(%d) failed: %d", i, ret)
		}
	}
	if ret, _, _ := waveInStart.Call(handle); ret != 0 {
		return fmt.Errorf("waveInStart failed: %d", ret)
	}

	tracker := newWinMMDoneTracker(winmmBufCount)
	started := time.Now()
	lastProgress := started
	for {
		select {
		case <-ctx.Done():
			return nil
		default:
		}

		progress := false
		for i := range headers {
			h := &headers[i]
			// 只在 WHDR_DONE 后消费：此时 BytesRecorded 才是驱动提交的完整段；
			// 未 done 的缓冲一律不读（禁止提前消费驱动缓冲）。
			if !tracker.Observe(i, h.Flags&whdrDone != 0) {
				continue
			}
			n := int(h.BytesRecorded)
			if n > len(bufs[i]) {
				n = len(bufs[i])
			}
			ring.Write(bufs[i][:n])
			progress = true
			// 归还缓冲：header 已在初始化时 Prepare 一次，循环中不再
			// Unprepare/Prepare，也不手动清零 Flags —— WHDR_DONE/WHDR_INQUEUE
			// 由驱动维护（waveInAddBuffer 入队时驱动清 DONE、置 INQUEUE）。
			// 仅在驱动已交还缓冲（WHDR_DONE）后清零 BytesRecorded，避免旧长度
			// 残留，然后直接把仍处于 prepared 状态的 header 重新入队。
			h.BytesRecorded = 0
			if ret, _, _ := waveInAdd.Call(handle, uintptr(unsafe.Pointer(h)), unsafe.Sizeof(*h)); ret != 0 {
				// 入队失败：缓冲仍归应用所有，不得 Recycle（防重复消费），
				// 直接终止；defer 中 Stop+Reset 会收回其余缓冲并统一 Unprepare。
				return fmt.Errorf("waveInAddBuffer(re-add) failed: %d", ret)
			}
			tracker.Recycle(i)
		}
		if progress {
			lastProgress = time.Now()
		} else if time.Since(started) > time.Second && time.Since(lastProgress) > winmmStallTimeout {
			return fmt.Errorf("capture stalled: no data for %v", winmmStallTimeout)
		}
		time.Sleep(winmmPollInterval)
	}
}
