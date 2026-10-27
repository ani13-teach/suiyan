package recorder

import (
	"context"
	"errors"
	"testing"
	"time"
)

// errFakeFailure 模拟引擎故障。
var errFakeFailure = errors.New("fake engine failure")

// exitEngine 记录 run 开始与退出时机；退出前模拟设备释放耗时。
type exitEngine struct {
	id      string
	started chan struct{}
	exited  chan struct{}
	delay   time.Duration
	produce bool // 运行期间向 ring 写入数据（供 Warm 判定 Ready）
}

func (f *exitEngine) name() string { return f.id }

func (f *exitEngine) run(ctx context.Context, ring *Ring) error {
	if f.started != nil {
		close(f.started)
	}
	if f.produce {
		chunk := make([]byte, 320)
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				goto exit
			case <-ticker.C:
				ring.Write(chunk)
			}
		}
	}
	<-ctx.Done()
exit:
	if f.delay > 0 {
		time.Sleep(f.delay) // 模拟释放设备的耗时
	}
	if f.exited != nil {
		close(f.exited)
	}
	return nil
}

// gateEngine 可先向 ring 写入旧数据并立即失败（模拟上一后端故障后其数据残留），
// 或阻塞到 gate 关闭才开始产出；用于验证 Ready 判定不会把旧数据当作新后端就绪的证据。
type gateEngine struct {
	id               string
	gate             chan struct{}
	started          chan struct{}
	prefill          []byte // 启动时先写入 ring 的数据
	failAfterPrefill bool   // 写完旧数据后立即返回错误（上一后端故障）
}

func (f *gateEngine) name() string { return f.id }

func (f *gateEngine) run(ctx context.Context, ring *Ring) error {
	if len(f.prefill) > 0 {
		ring.Write(f.prefill)
	}
	if f.started != nil {
		close(f.started)
	}
	if f.failAfterPrefill {
		return errFakeFailure
	}
	select {
	case <-ctx.Done():
		return nil
	case <-f.gate:
	}
	chunk := make([]byte, 320)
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

func TestRunEngineWaitsForEngineExit(t *testing.T) {
	r := New()
	defer r.Close()
	eng := &exitEngine{id: "exit", started: make(chan struct{}), exited: make(chan struct{}), delay: 50 * time.Millisecond}
	done := make(chan error, 1)
	go func() { done <- r.runEngine(eng) }()

	select {
	case <-eng.started:
	case <-time.After(2 * time.Second):
		t.Fatal("engine run not started")
	}

	r.cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runEngine after cancel: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("runEngine did not return after ctx cancel")
	}
	// runEngine 返回时引擎 goroutine 必须已退出（设备已释放）
	select {
	case <-eng.exited:
	default:
		t.Fatal("engine goroutine still running after runEngine returned")
	}
}

func TestCloseWaitsForEngineExit(t *testing.T) {
	exited := make(chan struct{})
	wasapi := &exitEngine{id: "wasapi", exited: exited, delay: 50 * time.Millisecond, produce: true}
	winmm := &fakeEngine{id: "winmm", failNext: 0, produce: true}

	origW, origM := newWASAPIEngine, newWinMMEngine
	newWASAPIEngine = func() captureEngine { return wasapi }
	newWinMMEngine = func() captureEngine { return winmm }
	defer func() { newWASAPIEngine, newWinMMEngine = origW, origM }()

	r := New()
	wctx, wcancel := context.WithTimeout(context.Background(), 2*time.Second)
	if err := r.Warm(wctx); err != nil {
		t.Fatalf("warm: %v", err)
	}
	wcancel()

	closed := make(chan struct{})
	go func() { r.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("Close deadlocked")
	}
	// Close 返回时引擎 goroutine 必须已退出（设备已释放）
	select {
	case <-exited:
	default:
		t.Fatal("engine goroutine still running after Close returned")
	}
}

func TestReadyRequiresFreshData(t *testing.T) {
	// wasapi：写入旧数据后立即失败（模拟上一后端故障，其数据残留在 ring 中）；
	// winmm：阻塞到 gate 关闭才开始产出新数据。
	wasapi := &gateEngine{id: "wasapi", gate: make(chan struct{}), started: make(chan struct{}), prefill: make([]byte, 320), failAfterPrefill: true}
	winmm := &gateEngine{id: "winmm", gate: make(chan struct{}), started: make(chan struct{})}

	origW, origM := newWASAPIEngine, newWinMMEngine
	newWASAPIEngine = func() captureEngine { return wasapi }
	newWinMMEngine = func() captureEngine { return winmm }
	defer func() { newWASAPIEngine, newWinMMEngine = origW, origM }()

	r := New()
	defer r.Close()

	wctx, wcancel := context.WithCancel(context.Background())
	defer wcancel()
	go func() { _ = r.Warm(wctx) }()

	// 等回退后的 winmm 引擎启动（此时 wasapi 已写完旧数据并失败）
	select {
	case <-winmm.started:
	case <-time.After(2 * time.Second):
		t.Fatal("fallback engine not started")
	}
	// ring 中只有 wasapi 留下的旧数据，winmm 尚无新数据 → 不得 Ready
	if r.ring.Total() == 0 {
		t.Fatal("stale data missing from ring")
	}
	if r.Ready() {
		t.Fatal("Ready must not be set by stale data from previous run")
	}

	// 放行：新数据流入后应置为 Ready，且后端标识更新为 winmm
	close(winmm.gate)
	deadline := time.Now().Add(2 * time.Second)
	for !r.Ready() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !r.Ready() {
		t.Fatal("Ready not set after fresh data flowed")
	}
	if got := r.Backend(); got != "winmm" {
		t.Fatalf("backend = %q, want winmm", got)
	}
}
