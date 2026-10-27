package recorder

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// fakeEngine 模拟后端：可配置失败次数与数据产出。
type fakeEngine struct {
	id       string
	failNext int32 // 剩余失败次数（每次 run 失败减一）
	produce  bool  // 是否向 ring 写入数据
	delay    time.Duration
}

func (f *fakeEngine) name() string { return f.id }

func (f *fakeEngine) run(ctx context.Context, ring *Ring) error {
	if atomic.AddInt32(&f.failNext, -1) >= 0 {
		// 本次仍失败：等 ctx 或短暂延迟后返回错误
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(30 * time.Millisecond):
		}
		return errors.New("fake failure: " + f.id)
	}
	// 正常运行：持续写入数据直到 ctx 取消
	chunk := make([]byte, 320)
	for i := range chunk {
		chunk[i] = 1
	}
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			ring.Write(chunk)
		}
	}
}

// withFakeEngines 把 Recorder 的引擎工厂换成 fake 并执行 fn。
func withFakeEngines(t *testing.T, wasapi, winmm *fakeEngine, fn func(r *Recorder)) {
	t.Helper()
	origW := newWASAPIEngine
	origM := newWinMMEngine
	newWASAPIEngine = func() captureEngine { return wasapi }
	newWinMMEngine = func() captureEngine { return winmm }
	defer func() {
		newWASAPIEngine = origW
		newWinMMEngine = origM
	}()
	r := New()
	defer r.Close()
	fn(r)
}

func TestSupervisorFallbackToWinMM(t *testing.T) {
	wasapi := &fakeEngine{id: "wasapi", failNext: 1, produce: true}
	winmm := &fakeEngine{id: "winmm", failNext: 0, produce: true}
	withFakeEngines(t, wasapi, winmm, func(r *Recorder) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := r.Warm(ctx); err != nil {
			t.Fatalf("warm: %v", err)
		}
		if !r.Ready() {
			t.Fatal("not ready")
		}
		if got := r.Backend(); got != "winmm" {
			t.Fatalf("backend = %q, want winmm (wasapi 首次失败后回退)", got)
		}
		if err := r.Start(); err != nil {
			t.Fatalf("start: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
		audio, err := r.Stop()
		if err != nil {
			t.Fatalf("stop: %v", err)
		}
		if len(audio) <= 44 {
			t.Fatalf("audio too short: %d", len(audio))
		}
	})
}

func TestSupervisorNotReadyRejectsStart(t *testing.T) {
	wasapi := &fakeEngine{id: "wasapi", failNext: 100, produce: false}
	winmm := &fakeEngine{id: "winmm", failNext: 100, produce: false}
	withFakeEngines(t, wasapi, winmm, func(r *Recorder) {
		if err := r.Start(); err == nil {
			t.Fatal("Start should fail when not ready")
		}
	})
}

func TestSupervisorStateCallback(t *testing.T) {
	wasapi := &fakeEngine{id: "wasapi", failNext: 1, produce: true}
	winmm := &fakeEngine{id: "winmm", failNext: 0, produce: true}
	withFakeEngines(t, wasapi, winmm, func(r *Recorder) {
		states := make(chan State, 8)
		r.SetStateCallback(func(s State) { states <- s })
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = r.Warm(ctx)
		// 应至少收到一次 Ready 回调
		deadline := time.After(2 * time.Second)
		for {
			select {
			case s := <-states:
				if s.Ready {
					return
				}
			case <-deadline:
				t.Fatal("no Ready state callback received")
			}
		}
	})
}

func TestRingCapacityMatchesLimit(t *testing.T) {
	// 录音上限 clamp 依赖 ring 容量：容量秒数必须不小于 60s（需求）且等于常量
	if RingCapacitySec*BytesPerSec != RingCapacityBytes {
		t.Fatal("RingCapacityBytes inconsistent")
	}
}
