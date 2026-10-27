//go:build windows

package recorder

import "testing"

func TestWritePacketDirect(t *testing.T) {
	e := &wasapiEngine{}
	ring := NewRing(1 << 20)

	data := []byte{1, 2, 3, 4}
	e.writePacket(ring, nil, &data[0], 0, 2, 2)
	if ring.Total() != 4 {
		t.Fatalf("total = %d, want 4", ring.Total())
	}
	snap := ring.Snapshot(0)
	for i, b := range snap {
		if b != data[i] {
			t.Fatalf("byte %d = %d, want %d", i, b, data[i])
		}
	}
}

func TestWritePacketSilentFlagWritesSilence(t *testing.T) {
	e := &wasapiEngine{}
	ring := NewRing(1 << 20)

	data := []byte{9, 9, 9, 9}
	// AUDCLNT_BUFFERFLAGS_SILENT：忽略 data 内容，写入等长静音
	e.writePacket(ring, nil, &data[0], audclntBufferflagsSilent, 2, 2)
	if ring.Total() != 4 {
		t.Fatalf("total = %d, want 4", ring.Total())
	}
	snap := ring.Snapshot(0)
	for i, b := range snap {
		if b != 0 {
			t.Fatalf("silent byte %d = %d, want 0", i, b)
		}
	}
}

func TestWritePacketNilDataWritesSilence(t *testing.T) {
	e := &wasapiEngine{}
	ring := NewRing(1 << 20)

	// data==nil（无论 flag）：写入对应长度的静音 PCM
	e.writePacket(ring, nil, nil, 0, 3, 2)
	if ring.Total() != 6 {
		t.Fatalf("total = %d, want 6", ring.Total())
	}
	snap := ring.Snapshot(0)
	for i, b := range snap {
		if b != 0 {
			t.Fatalf("silent byte %d = %d, want 0", i, b)
		}
	}

	// 零帧不写入
	e.writePacket(ring, nil, nil, audclntBufferflagsSilent, 0, 2)
	if ring.Total() != 6 {
		t.Fatalf("zero-frame packet changed total: %d", ring.Total())
	}
}

func TestWritePacketSilenceThroughConverter(t *testing.T) {
	e := &wasapiEngine{}
	ring := NewRing(1 << 20)

	// 16-bit 立体声 48kHz：静音包经下混+重采样后仍必须全零
	conv, err := NewConverter(AudioFormat{Channels: 2, SampleRate: 48000, Bits: 16, BytesPerSample: 2})
	if err != nil {
		t.Fatal(err)
	}
	e.writePacket(ring, conv, nil, audclntBufferflagsSilent, 4800, 4) // 100ms 静音
	snap := ring.Snapshot(0)
	if len(snap) == 0 {
		t.Fatal("converter produced no output for silence")
	}
	for i, b := range snap {
		if b != 0 {
			t.Fatalf("converted silence byte %d = %d, want 0", i, b)
		}
	}
}

func TestWritePacketSilence8BitUses0x80(t *testing.T) {
	e := &wasapiEngine{}
	ring := NewRing(1 << 20)

	// 8-bit PCM 静音样本是 0x80：(0x80-128)/128 = 0，转换后应为全零；
	// 若错误地填 0x00，归一化后为 -1.0，输出会出现非零大幅值。
	conv, err := NewConverter(AudioFormat{Channels: 1, SampleRate: 8000, Bits: 8, BytesPerSample: 1})
	if err != nil {
		t.Fatal(err)
	}
	e.writePacket(ring, conv, nil, audclntBufferflagsSilent, 800, 1) // 100ms 静音
	snap := ring.Snapshot(0)
	if len(snap) == 0 {
		t.Fatal("converter produced no output for silence")
	}
	for i, b := range snap {
		if b != 0 {
			t.Fatalf("8-bit silence converted to nonzero byte %d = %d", i, b)
		}
	}
}

func TestWritePacketRealDataThroughConverter(t *testing.T) {
	e := &wasapiEngine{}
	ring := NewRing(1 << 20)

	conv, err := NewConverter(AudioFormat{Channels: 1, SampleRate: 16000, Bits: 16, BytesPerSample: 2})
	if err != nil {
		t.Fatal(err)
	}
	// 1kHz 方波数据：转换后必须非零（与静音路径区分）
	raw := make([]byte, 1600)
	for i := 0; i < len(raw); i += 2 {
		if (i/2)%16 < 8 {
			raw[i] = 0x00
			raw[i+1] = 0x40 // 16384
		} else {
			raw[i] = 0x00
			raw[i+1] = 0xC0 // -16384
		}
	}
	e.writePacket(ring, conv, &raw[0], 0, 800, 2)
	snap := ring.Snapshot(0)
	if len(snap) == 0 {
		t.Fatal("converter produced no output")
	}
	nonzero := false
	for _, b := range snap {
		if b != 0 {
			nonzero = true
			break
		}
	}
	if !nonzero {
		t.Fatal("real data converted to all zeros")
	}
}
