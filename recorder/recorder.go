package recorder

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// State 描述采集后端当前状态。
type State struct {
	Ready   bool   // 音频数据是否正在流入
	Backend string // "wasapi" | "winmm" | ""
	Detail  string // 附加说明（错误等）
}

func (s State) String() string {
	if s.Ready {
		return "就绪（" + s.Backend + "）"
	}
	if s.Backend != "" {
		return "降级（" + s.Backend + "）：" + s.Detail
	}
	return "降级：" + s.Detail
}

// captureEngine 是常驻采集后端：把 PCM16 mono 持续写入 ring。
// run 阻塞直到 ctx 取消（返回 nil）或发生不可恢复错误（返回 error，由 supervisor 决定重试/换后端）。
// 资源清理必须在 run 返回前完成。
type captureEngine interface {
	name() string
	run(ctx context.Context, ring *Ring) error
}

// engineCandidate 带冷却时间，避免失败的引擎被热循环重试。
type engineCandidate struct {
	engine captureEngine
	until  time.Time // 冷却截止时间
}

// Recorder 管理常驻采集与录音区间标记。
// 生命周期：New → (可选 SetStateCallback) → Warm → Start/Stop… → Close。
// Start/Stop 只做区间标记（O(1) 快照），不会阻塞采集；与 Close 并发安全。
type Recorder struct {
	mu         sync.Mutex
	ring       *Ring
	ready      bool
	backend    string
	detail     string
	recording  bool
	startMark  uint64
	stream     *PCMStream
	closed     bool
	supervised bool
	stateCb    func(State)
	ctx        context.Context
	cancel     context.CancelFunc
	wg         sync.WaitGroup
	trigger    chan struct{} // 通知 supervisor 立即重试
	warmDone   chan struct{} // 首次有数据时关闭
	warmOnce   sync.Once
}

func New() *Recorder {
	ctx, cancel := context.WithCancel(context.Background())
	return &Recorder{
		ring:     NewRing(RingCapacityBytes),
		ctx:      ctx,
		cancel:   cancel,
		trigger:  make(chan struct{}, 1),
		warmDone: make(chan struct{}),
	}
}

// SetStateCallback 注册状态变化回调（异步调用，不得阻塞）。
func (r *Recorder) SetStateCallback(cb func(State)) {
	r.mu.Lock()
	r.stateCb = cb
	r.mu.Unlock()
}

// Warm 启动采集监督循环并等待首批音频数据；ctx 取消（如超时）时返回错误，
// 后台仍会持续重试直到 Close。
func (r *Recorder) Warm(ctx context.Context) error {
	r.mu.Lock()
	if !r.closed && !r.supervised {
		r.supervised = true
		r.wg.Add(1)
		go r.supervise()
	}
	r.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-r.warmDone:
		return nil
	}
}

// Ready 报告音频是否正在流入。
func (r *Recorder) Ready() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ready
}

// Backend 返回当前后端标识（"wasapi"/"winmm"/""）。
func (r *Recorder) Backend() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.backend
}

// Start 标记录音区间起点。设备未就绪或已在录音时返回错误。
func (r *Recorder) Start() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return fmt.Errorf("recorder is closed")
	}
	if !r.ready {
		return fmt.Errorf("recorder not ready: %s", r.detail)
	}
	if r.recording {
		return fmt.Errorf("recorder already recording")
	}
	r.startMark = r.ring.Total()
	r.stream = nil
	r.recording = true
	return nil
}

// Stop 结束录音并返回该区间的 WAV 数据（16kHz mono PCM16）。
// 同步执行，仅做环形缓冲快照；与下一次 Start 之间无竞态（调用方需串行调用）。
func (r *Recorder) Stop() ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, fmt.Errorf("recorder is closed")
	}
	if !r.recording {
		return nil, fmt.Errorf("recorder is not recording")
	}
	if r.stream != nil {
		r.stream.finish(r.ring.Total())
	}
	pcm := r.ring.Snapshot(r.startMark)
	r.recording = false
	return wav(pcm, TargetSampleRate, TargetChannels, TargetBits), nil
}

// Close 停止采集并释放资源；可并发调用，幂等。
func (r *Recorder) Close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	if r.stream != nil {
		r.stream.finish(r.ring.Total())
	}
	r.cancel()
	r.mu.Unlock()
	r.wg.Wait()
}

// supervise 保证恰好一个后端在运行；失败时按 wasapi → winmm 顺序回退并带冷却重试。
func (r *Recorder) supervise() {
	defer r.wg.Done()
	candidates := []engineCandidate{
		{engine: newWASAPIEngine()},
		{engine: newWinMMEngine()},
	}
	for {
		if r.isClosed() {
			return
		}
		started := false
		for i := range candidates {
			c := &candidates[i]
			if r.isClosed() {
				return
			}
			if time.Now().Before(c.until) {
				continue
			}
			started = true
			err := r.runEngine(c.engine)
			if err == nil {
				return // ctx 已取消
			}
			if r.isClosed() {
				return
			}
			// 该引擎失败：冷却 30s，切换到下一个
			c.until = time.Now().Add(30 * time.Second)
			r.setState(false, c.engine.name(), err.Error())
		}
		if !started {
			r.setState(false, "", "所有后端冷却中")
		}
		select {
		case <-r.ctx.Done():
			return
		case <-r.trigger:
		case <-time.After(5 * time.Second):
		}
	}
}

// runEngine 运行一个引擎直到出错或取消；期间等待首批数据以置为 Ready。
// 返回前必须等引擎 goroutine 完全退出（其 run 返回前已完成设备释放），
// 否则 Close 返回时设备可能仍被占用。
func (r *Recorder) runEngine(eng captureEngine) error {
	// 只把本次 run 开始之后写入 ring 的数据视为该后端就绪的证据，
	// 避免把上一引擎留下的旧数据误判为新后端已就绪。
	startTotal := r.ring.Total()

	done := make(chan error, 1)
	go func() {
		done <- eng.run(r.ctx, r.ring)
	}()

	r.setState(false, eng.name(), "预热中")
	// 等待首批数据（设备冷启动最慢 8s；引擎自身也会做停滞检测）
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-r.ctx.Done():
			// 引擎收到取消后会自行退出并释放设备；阻塞等待其退出，
			// 保证 Close 返回时设备已释放。引擎均在数百毫秒内响应取消。
			return <-done
		case err := <-done:
			// 引擎已自行退出（失败或取消），无需再等待
			return err
		case <-ticker.C:
			if r.ring.Total() > startTotal && !r.isReady() {
				r.markReady(eng.name())
			}
		}
	}
}

// markReady 置为就绪并关闭 warmDone（仅一次）。
func (r *Recorder) markReady(backend string) {
	r.mu.Lock()
	r.ready = true
	r.backend = backend
	r.detail = ""
	r.mu.Unlock()
	r.warmOnce.Do(func() { close(r.warmDone) })
	r.notify()
}

func (r *Recorder) setState(ready bool, backend, detail string) {
	r.mu.Lock()
	r.ready = ready
	if backend != "" {
		r.backend = backend
	}
	r.detail = detail
	r.mu.Unlock()
	r.notify()
}

func (r *Recorder) notify() {
	r.mu.Lock()
	cb := r.stateCb
	s := State{Ready: r.ready, Backend: r.backend, Detail: r.detail}
	r.mu.Unlock()
	if cb != nil {
		cb(s)
	}
}

func (r *Recorder) isClosed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closed
}

func (r *Recorder) isReady() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ready
}
