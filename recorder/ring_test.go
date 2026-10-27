package recorder

import (
	"bytes"
	"encoding/binary"
	"sync"
	"testing"
)

func TestRingWriteRead(t *testing.T) {
	r := NewRing(16)
	if r.Cap() != 16 {
		t.Fatalf("cap = %d", r.Cap())
	}
	r.Write([]byte("abcdef"))
	if r.Total() != 6 {
		t.Fatalf("total = %d", r.Total())
	}
	got := r.Snapshot(0)
	if string(got) != "abcdef" {
		t.Fatalf("snapshot = %q", got)
	}
	// 区间读取
	got = r.Snapshot(2)
	if string(got) != "cdef" {
		t.Fatalf("snapshot(2) = %q", got)
	}
}

func TestRingWrap(t *testing.T) {
	r := NewRing(16)
	for i := 0; i < 3; i++ {
		r.Write([]byte("0123456789abcdef")) // 恰好填满
	}
	if r.Total() != 48 {
		t.Fatalf("total = %d", r.Total())
	}
	got := r.Snapshot(0)
	if string(got) != "0123456789abcdef" {
		t.Fatalf("snapshot(0) = %q", got)
	}
	// 从第二次填充起点开始读
	got = r.Snapshot(16)
	if string(got) != "0123456789abcdef" {
		t.Fatalf("snapshot(16) = %q", got)
	}
}

func TestRingSnapshotClampsToCapacity(t *testing.T) {
	r := NewRing(32)
	r.Write(bytes.Repeat([]byte{1}, 100))
	got := r.Snapshot(0)
	if len(got) != 32 {
		t.Fatalf("len = %d, want 32", len(got))
	}
	if !bytes.Equal(got, bytes.Repeat([]byte{1}, 32)) {
		t.Fatal("content mismatch")
	}
	// 大块写入也只保留最近容量
	r.Write(bytes.Repeat([]byte{2}, 64))
	got = r.Snapshot(0)
	if len(got) != 32 || !bytes.Equal(got, bytes.Repeat([]byte{2}, 32)) {
		t.Fatal("big write clamp mismatch")
	}
}

func TestRingSnapshotAfterTotal(t *testing.T) {
	r := NewRing(16)
	r.Write([]byte("abc"))
	if got := r.Snapshot(10); got != nil {
		t.Fatalf("snapshot(10) = %q, want nil", got)
	}
}

func TestRingConcurrent(t *testing.T) {
	r := NewRing(4096)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		chunk := bytes.Repeat([]byte{7}, 100)
		for i := 0; i < 100; i++ {
			r.Write(chunk)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			_ = r.Snapshot(0)
			_ = r.Total()
		}
	}()
	wg.Wait()
	if r.Total() != 10000 {
		t.Fatalf("total = %d", r.Total())
	}
}

func TestWavStructure(t *testing.T) {
	pcm := bytes.Repeat([]byte{0, 0}, 100)
	w := wav(pcm, 16000, 1, 16)
	if len(w) != 44+len(pcm) {
		t.Fatalf("length = %d, want %d", len(w), 44+len(pcm))
	}
	checks := []struct {
		off  int
		want []byte
	}{
		{0, []byte("RIFF")},
		{8, []byte("WAVE")},
		{12, []byte("fmt ")},
		{36, []byte("data")},
	}
	for _, c := range checks {
		if !bytes.Equal(w[c.off:c.off+4], c.want) {
			t.Errorf("offset %d = %q, want %q", c.off, w[c.off:c.off+4], c.want)
		}
	}
	if got := binary.LittleEndian.Uint32(w[4:8]); got != uint32(36+len(pcm)) {
		t.Errorf("RIFF size = %d, want %d", got, 36+len(pcm))
	}
	if got := binary.LittleEndian.Uint32(w[40:44]); got != uint32(len(pcm)) {
		t.Errorf("data size = %d, want %d", got, len(pcm))
	}
	if got := binary.LittleEndian.Uint16(w[24:26]); got != 16000 {
		t.Errorf("sample rate = %d, want 16000", got)
	}
	if !bytes.Equal(w[44:], pcm) {
		t.Errorf("pcm payload mismatch")
	}
}
