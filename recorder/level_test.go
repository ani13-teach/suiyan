package recorder

import (
	"encoding/binary"
	"math"
	"sync"
	"testing"
)

func levelPCM(sample int16, count int) []byte {
	pcm := make([]byte, count*2)
	for i := 0; i < len(pcm); i += 2 {
		binary.LittleEndian.PutUint16(pcm[i:], uint16(sample))
	}
	return pcm
}

func TestLevelSignedPCM(t *testing.T) {
	for _, sample := range []int16{0, 16384, -16384, 32767, -32768} {
		r := New()
		r.ready = true
		if err := r.Start(); err != nil {
			t.Fatal(err)
		}
		r.ring.Write(levelPCM(sample, 400))
		want := math.Abs(float64(sample) / 32768)
		if got := r.Level(); math.Abs(got-want) > 1e-9 {
			t.Errorf("sample %d: level = %f, want %f", sample, got, want)
		}
		r.Close()
	}
}

func TestLevelIgnoresPreviousRecording(t *testing.T) {
	r := New()
	defer r.Close()
	r.ready = true
	r.ring.Write(levelPCM(32767, 400))
	if got := r.Level(); got != 0 {
		t.Fatalf("idle level = %f", got)
	}
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	if got := r.Level(); got != 0 {
		t.Fatalf("previous audio leaked: %f", got)
	}
	r.ring.Write(levelPCM(16384, 200))
	if got := r.Level(); got != 0.5 {
		t.Fatalf("recording level = %f", got)
	}
	if _, err := r.Stop(); err != nil {
		t.Fatal(err)
	}
	if got := r.Level(); got != 0 {
		t.Fatalf("stopped level = %f", got)
	}
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	if got := r.Level(); got != 0 {
		t.Fatalf("new recording level = %f", got)
	}
	r.Close()
	if got := r.Level(); got != 0 {
		t.Fatalf("closed level = %f", got)
	}
}

func TestLevelUsesLatestAudio(t *testing.T) {
	r := New()
	defer r.Close()
	r.ready = true
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	r.ring.Write(levelPCM(32767, TargetSampleRate))
	r.ring.Write(make([]byte, BytesPerSec/20))
	if got := r.Level(); got != 0 {
		t.Fatalf("old loud audio remains: %f", got)
	}
}

func TestLevelConcurrentCapture(t *testing.T) {
	r := New()
	defer r.Close()
	r.ready = true
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		pcm := levelPCM(-32768, 160)
		for i := 0; i < 100; i++ {
			r.ring.Write(pcm)
		}
	}()
	for i := 0; i < 100; i++ {
		if level := r.Level(); level < 0 || level > 1 {
			t.Errorf("invalid level: %f", level)
		}
	}
	wg.Wait()
}
