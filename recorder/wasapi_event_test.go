//go:build windows

package recorder

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/go-ole/go-ole"
	"github.com/moutend/go-wca/pkg/wca"
	"golang.org/x/sys/windows"
)

// fakeCaptureClient 是 packetSource 的内存实现：按队列吐包，
// GetBuffer/ReleaseBuffer 成对消费队首包。
type fakeCaptureClient struct {
	packets  []fakePacket
	nextErr  error // 注入 GetNextPacketSize 错误
	bufErr   error // 注入 GetBuffer 错误
	relErr   error // 注入 ReleaseBuffer 错误
	released []uint32
}

type fakePacket struct {
	data   []byte
	frames uint32
	flags  uint32
}

func (f *fakeCaptureClient) GetNextPacketSize(framesInNextPacket *uint32) error {
	if f.nextErr != nil {
		return f.nextErr
	}
	if len(f.packets) == 0 {
		*framesInNextPacket = 0
		return nil
	}
	*framesInNextPacket = f.packets[0].frames
	return nil
}

func (f *fakeCaptureClient) GetBuffer(data **byte, framesToRead, flags *uint32, devicePosition, qpcPosition *uint64) error {
	if f.bufErr != nil {
		return f.bufErr
	}
	if len(f.packets) == 0 {
		*framesToRead = 0
		return nil
	}
	p := f.packets[0]
	if len(p.data) > 0 {
		*data = &p.data[0]
	}
	*framesToRead = p.frames
	*flags = p.flags
	return nil
}

func (f *fakeCaptureClient) ReleaseBuffer(framesRead uint32) error {
	if f.relErr != nil {
		return f.relErr
	}
	f.released = append(f.released, framesRead)
	f.packets = f.packets[1:]
	return nil
}

// alwaysTimeoutWaiter 模拟事件始终未触发（仅超时醒来）。
func alwaysTimeoutWaiter(context.Context) (bool, error) { return false, nil }

func TestEventCallbackFlag(t *testing.T) {
	// 事件驱动是硬性要求：两条 Initialize 路径（直接格式 / 混音格式）
	// 都必须携带 AUDCLNT_STREAMFLAGS_EVENTCALLBACK。
	if wasapiStreamFlags != wca.AUDCLNT_STREAMFLAGS_EVENTCALLBACK {
		t.Fatalf("wasapiStreamFlags = %#x, want %#x", wasapiStreamFlags, wca.AUDCLNT_STREAMFLAGS_EVENTCALLBACK)
	}
	if wasapiStreamFlags&wca.AUDCLNT_STREAMFLAGS_EVENTCALLBACK == 0 {
		t.Fatal("EVENTCALLBACK flag not set")
	}
}

func TestDrainPacketsDrainsAll(t *testing.T) {
	e := &wasapiEngine{}
	ring := NewRing(1 << 20)
	cc := &fakeCaptureClient{packets: []fakePacket{
		{data: []byte{1, 2, 3, 4}, frames: 2, flags: 0},
		{data: []byte{5, 6}, frames: 1, flags: audclntBufferflagsSilent},
		{data: nil, frames: 3, flags: 0}, // nil data → 等长静音
	}}
	last := time.Now().Add(-time.Hour)
	if err := e.drainPackets(ring, cc, nil, 2, &last); err != nil {
		t.Fatalf("drainPackets: %v", err)
	}
	// 4 + 2(静音) + 6(静音) = 12 字节
	if got := ring.Total(); got != 12 {
		t.Fatalf("ring total = %d, want 12", got)
	}
	if len(cc.released) != 3 {
		t.Fatalf("released %d packets, want 3", len(cc.released))
	}
	if time.Since(last) > time.Second {
		t.Fatal("lastProgress not updated after drain")
	}
}

func TestDrainPacketsEmpty(t *testing.T) {
	e := &wasapiEngine{}
	ring := NewRing(1 << 20)
	cc := &fakeCaptureClient{}
	last := time.Now()
	if err := e.drainPackets(ring, cc, nil, 2, &last); err != nil {
		t.Fatalf("drainPackets on empty queue: %v", err)
	}
	if ring.Total() != 0 {
		t.Fatalf("ring total = %d, want 0", ring.Total())
	}
}

func TestDrainPacketsDeviceLossError(t *testing.T) {
	e := &wasapiEngine{}
	ring := NewRing(1 << 20)
	cc := &fakeCaptureClient{packets: []fakePacket{{data: []byte{1, 2}, frames: 1}}}
	cc.bufErr = ole.NewError(uintptr(audclntEDeviceInvalidated))
	last := time.Now()
	err := e.drainPackets(ring, cc, nil, 2, &last)
	if err == nil || !strings.Contains(err.Error(), "device lost") {
		t.Fatalf("err = %v, want device lost", err)
	}
}

func TestDrainPacketsPropagatesErrors(t *testing.T) {
	e := &wasapiEngine{}
	ring := NewRing(1 << 20)

	cc := &fakeCaptureClient{packets: []fakePacket{{data: []byte{1, 2}, frames: 1}}}
	cc.relErr = errors.New("release failed")
	if err := e.drainPackets(ring, cc, nil, 2, &time.Time{}); err == nil || !strings.Contains(err.Error(), "release failed") {
		t.Fatalf("ReleaseBuffer error not propagated: %v", err)
	}
}

func TestCaptureEventLoopEventDrivesDrain(t *testing.T) {
	e := &wasapiEngine{}
	ring := NewRing(1 << 20)
	cc := &fakeCaptureClient{packets: []fakePacket{
		{data: []byte{1, 2, 3, 4}, frames: 2},
		{data: []byte{5, 6}, frames: 1},
	}}
	signals := 1
	wait := func(context.Context) (bool, error) {
		if signals > 0 {
			signals--
			return true, nil
		}
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if err := e.captureEventLoop(ctx, ring, cc, nil, 2, wait); err != nil {
		t.Fatalf("captureEventLoop: %v", err)
	}
	// 一次事件触发应排空全部 2 个包（4+2=6 字节）
	if got := ring.Total(); got != 6 {
		t.Fatalf("ring total = %d, want 6", got)
	}
	if len(cc.released) != 2 {
		t.Fatalf("released %d packets, want 2", len(cc.released))
	}
}

func TestCaptureEventLoopStallDetection(t *testing.T) {
	old := wasapiStallTimeout
	wasapiStallTimeout = 60 * time.Millisecond
	defer func() { wasapiStallTimeout = old }()

	e := &wasapiEngine{}
	ring := NewRing(1 << 20)
	cc := &fakeCaptureClient{}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := e.captureEventLoop(ctx, ring, cc, nil, 2, alwaysTimeoutWaiter)
	if err == nil || !strings.Contains(err.Error(), "stalled") {
		t.Fatalf("err = %v, want stall error", err)
	}
}

func TestCaptureEventLoopCtxCancel(t *testing.T) {
	e := &wasapiEngine{}
	ring := NewRing(1 << 20)
	cc := &fakeCaptureClient{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := e.captureEventLoop(ctx, ring, cc, nil, 2, alwaysTimeoutWaiter); err != nil {
		t.Fatalf("captureEventLoop with canceled ctx: %v", err)
	}
}

func TestCaptureEventLoopWaiterError(t *testing.T) {
	e := &wasapiEngine{}
	ring := NewRing(1 << 20)
	cc := &fakeCaptureClient{}
	waitErr := errors.New("wait failed")
	wait := func(context.Context) (bool, error) { return false, waitErr }
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := e.captureEventLoop(ctx, ring, cc, nil, 2, wait)
	if !errors.Is(err, waitErr) {
		t.Fatalf("err = %v, want %v", err, waitErr)
	}
}

func TestWaitForEventTimeoutThenSignal(t *testing.T) {
	e := &wasapiEngine{}
	ev, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.eventHandle = ev
	defer e.closeEvent()

	ctx := context.Background()
	// 未触发：约 wasapiEventWaitMillis 后超时返回 false
	signaled, err := e.waitForEvent(ctx)
	if err != nil {
		t.Fatalf("waitForEvent: %v", err)
	}
	if signaled {
		t.Fatal("event should not be signaled before SetEvent")
	}

	if err := windows.SetEvent(ev); err != nil {
		t.Fatal(err)
	}
	signaled, err = e.waitForEvent(ctx)
	if err != nil {
		t.Fatalf("waitForEvent after SetEvent: %v", err)
	}
	if !signaled {
		t.Fatal("event should be signaled after SetEvent")
	}
}

func TestCloseEventIdempotent(t *testing.T) {
	e := &wasapiEngine{}
	ev, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.eventHandle = ev
	e.closeEvent()
	if e.eventHandle != 0 {
		t.Fatal("eventHandle not zeroed after close")
	}
	e.closeEvent() // 二次关闭不得 panic
}
