//go:build windows && integration

// 硬件集成测试：需要真实麦克风设备，仅在显式指定 -tags integration 时运行。
package recorder

import (
	"context"
	"testing"
	"time"
)

// TestRecorderRealDevice 用真实设备验证常驻采集 + 区间标记端到端流程。
func TestRecorderRealDevice(t *testing.T) {
	rec := New()
	defer rec.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := rec.Warm(ctx); err != nil {
		t.Fatalf("warm: %v", err)
	}
	t.Logf("backend=%s", rec.Backend())

	if err := rec.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	time.Sleep(500 * time.Millisecond)
	audio, err := rec.Stop()
	if err != nil {
		t.Fatalf("stop: %v", err)
	}
	if len(audio) <= 44 {
		t.Fatalf("audio too short: %d bytes", len(audio))
	}
	// 500ms 录音应有约 16000 采样（32000 字节 PCM + 44 头）
	want := 16000*2/2 + 44
	if len(audio) < want/2 {
		t.Fatalf("audio length %d, expected around %d", len(audio), want)
	}
}
