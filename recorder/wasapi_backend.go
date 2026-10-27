//go:build windows

package recorder

import (
	"context"
	"fmt"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"github.com/go-ole/go-ole"
	"github.com/moutend/go-wca/pkg/wca"
	"golang.org/x/sys/windows"
)

// wasapiEngine 基于 WASAPI 共享模式常驻采集，事件驱动
// （AUDCLNT_STREAMFLAGS_EVENTCALLBACK + SetEventHandle）：
// 音频引擎在数据就绪时触发事件，等待循环不再 5ms 轮询，
// 降低 CPU 占用与延迟抖动；事件触发后一次性排空所有待处理包。
// 首选精确 16kHz mono PCM16（多数引擎可直通）；失败则按设备混音格式采集，
// 经 Converter 下混/位深转换/重采样为 16kHz mono PCM16。
// 设备失效（AUDCLNT_E_DEVICE_INVALIDATED 等）或数据停滞时返回错误，
// 由 supervisor 自动重建或回退 WinMM。
type wasapiEngine struct {
	// eventHandle 是事件驱动采集的事件句柄（auto-reset，初始非信号态）。
	// run 创建、captureLoop 通过 SetEventHandle 交给 IAudioClient，
	// run 退出时由 closeEvent 关闭。
	eventHandle windows.Handle
}

// 引擎工厂（测试可替换）
var newWASAPIEngine = func() captureEngine { return &wasapiEngine{} }

func (e *wasapiEngine) name() string { return "wasapi" }

const (
	// 共享模式缓冲时长 100ms
	wasapiBufferHns = 10_000_000
	// 事件驱动采集的 Initialize 流标志。
	// 直接格式与混音格式两条 Initialize 路径都必须携带。
	wasapiStreamFlags = wca.AUDCLNT_STREAMFLAGS_EVENTCALLBACK
	// 事件等待单次超时（毫秒）：每 100ms 醒来一次，
	// 供 captureEventLoop 定期检查 ctx 取消与数据停滞。
	wasapiEventWaitMillis = 100
	// 完整的 AUDCLNT_E_* HRESULT
	audclntEDeviceInvalidated = 0x88890004
	audclntEEndpointCreate    = 0x8889000F
	audclntEServiceNotRunning = 0x88890010
	// AUDCLNT_BUFFERFLAGS_SILENT：包内为静音，data 可能为 nil
	audclntBufferflagsSilent = 0x2
)

var (
	// 数据停滞阈值：超过该时长无新数据视为设备失效。
	// 变量而非常量：单测可临时缩短以验证停滞检测路径。
	wasapiStallTimeout = 3 * time.Second
)

// coTaskMemFree 释放 GetMixFormat 返回的 CoTaskMemAlloc 内存。
// 直接用 syscall proc 调用（go-ole 的 CoTaskMemFree 收 uintptr，
// 经 unsafe.Pointer 转换会触发 go vet unsafeptr；此处为刻意 syscall）。
var coTaskMemFreeProc = syscall.NewLazyDLL("ole32.dll").NewProc("CoTaskMemFree")

func (e *wasapiEngine) run(ctx context.Context, ring *Ring) error {
	// COM 要求线程亲和；Go 协程会被调度到别的线程，必须锁住
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if err := ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED); err != nil {
		return fmt.Errorf("CoInitializeEx: %w", err)
	}
	defer ole.CoUninitialize()

	var de *wca.IMMDeviceEnumerator
	if err := wca.CoCreateInstance(wca.CLSID_MMDeviceEnumerator, 0, wca.CLSCTX_ALL, wca.IID_IMMDeviceEnumerator, &de); err != nil {
		return fmt.Errorf("create device enumerator: %w", err)
	}
	defer de.Release()

	var device *wca.IMMDevice
	if err := de.GetDefaultAudioEndpoint(wca.ECapture, wca.EConsole, &device); err != nil {
		return fmt.Errorf("get default capture endpoint: %w", err)
	}
	defer device.Release()

	var ac *wca.IAudioClient
	if err := device.Activate(wca.IID_IAudioClient, wca.CLSCTX_ALL, nil, &ac); err != nil {
		return fmt.Errorf("activate IAudioClient: %w", err)
	}
	defer ac.Release()

	// 事件驱动采集：事件句柄在 Initialize 前创建（auto-reset，初始非信号态），
	// 生命周期覆盖两条 Initialize 路径与 captureLoop，run 返回时统一关闭。
	ev, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		return fmt.Errorf("CreateEvent: %w", err)
	}
	e.eventHandle = ev
	defer e.closeEvent()

	// 首选格式：16kHz mono PCM16（无需转换）
	directFormat := &wca.WAVEFORMATEX{
		WFormatTag:      wca.WAVE_FORMAT_PCM,
		NChannels:       TargetChannels,
		NSamplesPerSec:  TargetSampleRate,
		NAvgBytesPerSec: TargetSampleRate * TargetChannels * TargetBits / 8,
		NBlockAlign:     TargetChannels * TargetBits / 8,
		WBitsPerSample:  TargetBits,
		CbSize:          0,
	}
	if err := ac.Initialize(wca.AUDCLNT_SHAREMODE_SHARED, wasapiStreamFlags, wasapiBufferHns, 0, directFormat, nil); err == nil {
		return e.captureLoop(ctx, ring, ac, nil, TargetChannels*TargetBits/8)
	}

	// 回退：按混音格式采集 + 转换（同样事件驱动）
	var mix *wca.WAVEFORMATEX
	if err := ac.GetMixFormat(&mix); err != nil {
		return fmt.Errorf("GetMixFormat: %w", err)
	}
	// GetMixFormat 返回 CoTaskMemAlloc 分配的内存，必须由调用方释放
	defer coTaskMemFreeProc.Call(uintptr(unsafe.Pointer(mix)))
	mixBytes := unsafe.Slice((*byte)(unsafe.Pointer(mix)), 18+int(mix.CbSize))
	af, err := ParseFormat(mixBytes)
	if err != nil {
		return fmt.Errorf("parse mix format: %w", err)
	}
	conv, err := NewConverter(af)
	if err != nil {
		return fmt.Errorf("converter: %w", err)
	}
	if err := ac.Initialize(wca.AUDCLNT_SHAREMODE_SHARED, wasapiStreamFlags, wasapiBufferHns, 0, mix, nil); err != nil {
		return fmt.Errorf("Initialize(mix format): %w", err)
	}
	return e.captureLoop(ctx, ring, ac, conv, af.FrameSize())
}

// closeEvent 关闭事件句柄（幂等；0 句柄直接忽略）。
func (e *wasapiEngine) closeEvent() {
	if e.eventHandle != 0 {
		windows.CloseHandle(e.eventHandle)
		e.eventHandle = 0
	}
}

// captureLoop 启动事件驱动流并持续把数据写入 ring，直到 ctx 取消（nil）或出错。
func (e *wasapiEngine) captureLoop(ctx context.Context, ring *Ring, ac *wca.IAudioClient, conv *Converter, frameBytes int) error {
	defer ac.Stop()

	var cc *wca.IAudioCaptureClient
	if err := ac.GetService(wca.IID_IAudioCaptureClient, &cc); err != nil {
		return fmt.Errorf("GetService(IAudioCaptureClient): %w", err)
	}
	defer cc.Release()

	// 事件驱动模式必须在 Start 之前把事件句柄交给 AudioClient
	// （否则 Start 返回 AUDCLNT_E_EVENTHANDLE_NOT_SET）。
	if err := ac.SetEventHandle(uintptr(e.eventHandle)); err != nil {
		return fmt.Errorf("SetEventHandle: %w", err)
	}

	if err := ac.Start(); err != nil {
		return fmt.Errorf("audio start: %w", err)
	}

	return e.captureEventLoop(ctx, ring, cc, conv, frameBytes, e.waitForEvent)
}

// captureEventWaiter 等待一次采集事件。
// 实现必须保证单次调用最多阻塞 wasapiEventWaitMillis 毫秒，
// 以便外层循环定期检查 ctx 取消与数据停滞。
// signaled=true 表示有数据可读。
type captureEventWaiter func(ctx context.Context) (signaled bool, err error)

// captureEventLoop 事件驱动的取数主循环（与具体 COM 对象解耦，可单测）：
//   - 事件触发 → drainPackets 排空所有待处理包；
//   - 等待超时醒来 → 检查 ctx 取消（循环顶部）与数据停滞；
//   - 停滞超时、设备丢失或取包失败 → 返回错误，由 supervisor 重建/回退。
func (e *wasapiEngine) captureEventLoop(ctx context.Context, ring *Ring, cc packetSource, conv *Converter, frameBytes int, wait captureEventWaiter) error {
	lastProgress := time.Now()
	for {
		select {
		case <-ctx.Done():
			return nil
		default:
		}

		signaled, err := wait(ctx)
		if err != nil {
			return err
		}
		if !signaled {
			// 定期醒来：超过阈值无新数据视为设备失效
			if time.Since(lastProgress) > wasapiStallTimeout {
				return fmt.Errorf("capture stalled: no data for %v", wasapiStallTimeout)
			}
			continue
		}

		if err := e.drainPackets(ring, cc, conv, frameBytes, &lastProgress); err != nil {
			return err
		}
	}
}

// packetSource 抽象 IAudioCaptureClient 的取包操作，便于单测。
// *wca.IAudioCaptureClient 满足该接口。
type packetSource interface {
	GetNextPacketSize(framesInNextPacket *uint32) error
	GetBuffer(data **byte, framesToRead, flags *uint32, devicePosition, qpcPosition *uint64) error
	ReleaseBuffer(framesRead uint32) error
}

// drainPackets 事件触发后一次性排空 capture client 中所有待处理包
// （GetNextPacketSize 返回 0 为止），每个包更新 lastProgress 供停滞检测使用。
func (e *wasapiEngine) drainPackets(ring *Ring, cc packetSource, conv *Converter, frameBytes int, lastProgress *time.Time) error {
	for {
		var frames uint32
		if err := cc.GetNextPacketSize(&frames); err != nil {
			return fmt.Errorf("GetNextPacketSize: %w", err)
		}
		if frames == 0 {
			return nil
		}

		var data *byte
		var flags uint32
		if err := cc.GetBuffer(&data, &frames, &flags, nil, nil); err != nil {
			if isDeviceLossError(err) {
				return fmt.Errorf("capture device lost: %w", err)
			}
			return fmt.Errorf("GetBuffer: %w", err)
		}
		e.writePacket(ring, conv, data, flags, frames, frameBytes)
		if err := cc.ReleaseBuffer(frames); err != nil {
			return fmt.Errorf("ReleaseBuffer: %w", err)
		}
		*lastProgress = time.Now()
	}
}

// waitForEvent 阻塞等待采集事件；每次最多阻塞 wasapiEventWaitMillis 毫秒，
// 超时返回 (false, nil)，由 captureEventLoop 检查 ctx 与停滞。
// 事件句柄由 run 创建、closeEvent 关闭，生命周期与引擎一致。
func (e *wasapiEngine) waitForEvent(ctx context.Context) (bool, error) {
	r, err := windows.WaitForSingleObject(e.eventHandle, wasapiEventWaitMillis)
	if err != nil {
		return false, fmt.Errorf("WaitForSingleObject: %w", err)
	}
	switch r {
	case windows.WAIT_OBJECT_0:
		return true, nil
	case uint32(windows.WAIT_TIMEOUT): // x/sys 中 WAIT_TIMEOUT 是 syscall.Errno 类型
		return false, nil
	default:
		return false, fmt.Errorf("WaitForSingleObject: unexpected result %#x", r)
	}
}

// writePacket 把一次 GetBuffer 的捕获包写入 ring。
// AUDCLNT_BUFFERFLAGS_SILENT 或 data==nil 时，按帧数写入等长静音 PCM，
// 保证录音区间内时间轴连续（无缺口），转换路径则把静音送入转换器以保持其内部状态对齐。
func (e *wasapiEngine) writePacket(ring *Ring, conv *Converter, data *byte, flags uint32, frames uint32, frameBytes int) {
	n := int(frames) * frameBytes
	if n <= 0 {
		return
	}
	if flags&audclntBufferflagsSilent != 0 || data == nil {
		silent := make([]byte, n)
		if conv != nil && conv.format.Bits == 8 {
			// 8-bit PCM 的静音样本是 0x80，不是 0x00
			for i := range silent {
				silent[i] = 0x80
			}
		}
		if conv == nil {
			ring.Write(silent)
		} else if pcm := conv.Push(silent); len(pcm) > 0 {
			ring.Write(pcm)
		}
		return
	}
	raw := unsafe.Slice(data, n)
	if conv == nil {
		ring.Write(raw)
	} else if pcm := conv.Push(raw); len(pcm) > 0 {
		ring.Write(pcm)
	}
}

// isDeviceLossError 判断错误是否表示设备失效（需要重建流）。
func isDeviceLossError(err error) bool {
	oe, ok := err.(*ole.OleError)
	if !ok {
		return false
	}
	switch uint32(oe.Code()) {
	case audclntEDeviceInvalidated, audclntEEndpointCreate, audclntEServiceNotRunning:
		return true
	}
	return false
}
