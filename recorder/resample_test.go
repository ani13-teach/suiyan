package recorder

import (
	"encoding/binary"
	"math"
	"testing"
)

// 生成正弦波采样（float，幅度 a）
func genSine(rate, freq int, seconds float64, a float32) []float32 {
	n := int(float64(rate) * seconds)
	out := make([]float32, n)
	for i := range out {
		out[i] = a * float32(math.Sin(2*math.Pi*float64(freq)*float64(i)/float64(rate)))
	}
	return out
}

// 估算主导频率（零交叉法，仅适用低频正弦）
func dominantFreq(rate int, pcm []int16) float64 {
	crossings := 0
	for i := 1; i < len(pcm); i++ {
		if (pcm[i-1] < 0 && pcm[i] >= 0) || (pcm[i-1] >= 0 && pcm[i] < 0) {
			crossings++
		}
	}
	return float64(crossings) / 2 / (float64(len(pcm)) / float64(rate))
}

func TestResampleDown3x(t *testing.T) {
	res, err := NewResampler(48000, 16000)
	if err != nil {
		t.Fatal(err)
	}
	in := genSine(48000, 1000, 0.5, 0.5)
	out := res.Process(in)
	out = append(out, res.Process(nil)...) // flush
	pcm := floatsToPCM16(out)
	wantLen := 16000 / 2 // 0.5s at 16k
	if len(pcm)/2 < wantLen-20 || len(pcm)/2 > wantLen+20 {
		t.Fatalf("output samples = %d, want ~%d", len(pcm)/2, wantLen)
	}
	freq := dominantFreq(16000, int16Slice(pcm))
	if math.Abs(freq-1000) > 15 {
		t.Fatalf("dominant freq = %.1f Hz, want ~1000", freq)
	}
	// 幅度应接近输入（滤波后略有衰减）
	peak := float64(0)
	for _, s := range int16Slice(pcm) {
		if a := math.Abs(float64(s) / 32767); a > peak {
			peak = a
		}
	}
	if peak < 0.35 || peak > 0.6 {
		t.Fatalf("peak amplitude = %.3f, want ~0.5", peak)
	}
}

func TestResampleAntiAlias(t *testing.T) {
	// 9kHz 正弦（>16k 输出奈奎斯特 8k）在降采样后应被滤除
	res, err := NewResampler(48000, 16000)
	if err != nil {
		t.Fatal(err)
	}
	in := genSine(48000, 9000, 0.5, 0.8)
	out := res.Process(in)
	out = append(out, res.Process(nil)...)
	pcm := int16Slice(floatsToPCM16(out))
	// 跳过启动瞬态（约 200 采样，流起点零填充的半核窗口）
	if len(pcm) < 400 {
		t.Fatalf("output too short: %d", len(pcm))
	}
	pcm = pcm[200:]
	peak := 0.0
	for _, s := range pcm {
		if a := math.Abs(float64(s) / 32767); a > peak {
			peak = a
		}
	}
	if peak > 0.05 {
		t.Fatalf("aliased peak = %.3f, want < 0.05", peak)
	}
}

func TestResample44100To16000(t *testing.T) {
	res, err := NewResampler(44100, 16000)
	if err != nil {
		t.Fatal(err)
	}
	in := genSine(44100, 440, 0.4, 0.6)
	out := res.Process(in)
	out = append(out, res.Process(nil)...)
	pcm := int16Slice(floatsToPCM16(out))
	freq := dominantFreq(16000, pcm)
	if math.Abs(freq-440) > 12 {
		t.Fatalf("dominant freq = %.1f Hz, want ~440", freq)
	}
}

func TestResampleChunked(t *testing.T) {
	// 分批送入与一次送入结果应一致
	in := genSine(48000, 2000, 0.3, 0.5)
	res1, _ := NewResampler(48000, 16000)
	var all1 []int16
	for i := 0; i < len(in); i += 997 {
		end := i + 997
		if end > len(in) {
			end = len(in)
		}
		all1 = append(all1, int16Slice(floatsToPCM16(res1.Process(in[i:end])))...)
	}
	all1 = append(all1, int16Slice(floatsToPCM16(res1.Process(nil)))...)

	res2, _ := NewResampler(48000, 16000)
	all2 := int16Slice(floatsToPCM16(res2.Process(in)))
	all2 = append(all2, int16Slice(floatsToPCM16(res2.Process(nil)))...)

	if len(all1) != len(all2) {
		t.Fatalf("chunked len %d != bulk len %d", len(all1), len(all2))
	}
	for i := range all1 {
		if math.Abs(float64(all1[i]-all2[i])) > 2 {
			t.Fatalf("sample %d differs: %d vs %d", i, all1[i], all2[i])
		}
	}
}

func TestResampleUpsample(t *testing.T) {
	res, err := NewResampler(8000, 16000)
	if err != nil {
		t.Fatal(err)
	}
	in := genSine(8000, 500, 0.3, 0.5)
	out := res.Process(in)
	out = append(out, res.Process(nil)...)
	pcm := int16Slice(floatsToPCM16(out))
	if len(pcm) < 8000*3/10 {
		t.Fatalf("upsample output too short: %d", len(pcm))
	}
	// 重采样不改变绝对频率：8k 的 500Hz → 16k 仍为 500Hz
	freq := dominantFreq(16000, pcm)
	if math.Abs(freq-500) > 30 {
		t.Fatalf("upsample freq = %.1f, want ~500", freq)
	}
}

func int16Slice(pcm []byte) []int16 {
	out := make([]int16, len(pcm)/2)
	for i := range out {
		out[i] = int16(binary.LittleEndian.Uint16(pcm[i*2:]))
	}
	return out
}

func TestParseFormatPCM16(t *testing.T) {
	h := make([]byte, 18)
	binary.LittleEndian.PutUint16(h[0:], 1)
	binary.LittleEndian.PutUint16(h[2:], 1)
	binary.LittleEndian.PutUint32(h[4:], 16000)
	binary.LittleEndian.PutUint16(h[12:], 2)
	binary.LittleEndian.PutUint16(h[14:], 16)
	af, err := ParseFormat(h)
	if err != nil {
		t.Fatal(err)
	}
	if af.Channels != 1 || af.SampleRate != 16000 || af.Bits != 16 || af.IsFloat || af.BytesPerSample != 2 {
		t.Fatalf("parsed = %+v", af)
	}
}

func TestParseFormatExtensibleFloat(t *testing.T) {
	// 常见混音格式：EXTENSIBLE float32 48k 立体声
	h := make([]byte, 40)
	binary.LittleEndian.PutUint16(h[0:], 0xFFFE)    // wFormatTag
	binary.LittleEndian.PutUint16(h[2:], 2)         // nChannels
	binary.LittleEndian.PutUint32(h[4:], 48000)     // nSamplesPerSec
	binary.LittleEndian.PutUint32(h[8:], 48000*2*4) // nAvgBytesPerSec
	binary.LittleEndian.PutUint16(h[12:], 8)        // nBlockAlign
	binary.LittleEndian.PutUint16(h[14:], 32)       // wBitsPerSample
	binary.LittleEndian.PutUint16(h[16:], 22)       // cbSize
	binary.LittleEndian.PutUint16(h[18:], 32)       // wValidBitsPerSample
	binary.LittleEndian.PutUint32(h[20:], 0x3)      // dwChannelMask（前左+前右）
	binary.LittleEndian.PutUint32(h[24:], 3)        // SubFormat.Data1 = KSDATAFORMAT_SUBTYPE_IEEE_FLOAT
	binary.LittleEndian.PutUint16(h[28:], 0)        // SubFormat.Data2
	binary.LittleEndian.PutUint16(h[30:], 0x0010)   // SubFormat.Data3
	h[32] = 0x80                                    // SubFormat.Data4[0]（KSDATAFORMAT 子类型 GUID 尾部）
	af, err := ParseFormat(h)
	if err != nil {
		t.Fatal(err)
	}
	if af.Channels != 2 || af.SampleRate != 48000 || af.Bits != 32 || !af.IsFloat || af.BytesPerSample != 4 {
		t.Fatalf("parsed = %+v", af)
	}
}

func TestParseFormatExtensiblePCM16(t *testing.T) {
	// 常见混音格式：EXTENSIBLE PCM16 48k 立体声
	h := make([]byte, 40)
	binary.LittleEndian.PutUint16(h[0:], 0xFFFE)
	binary.LittleEndian.PutUint16(h[2:], 2)
	binary.LittleEndian.PutUint32(h[4:], 48000)
	binary.LittleEndian.PutUint32(h[8:], 48000*2*2)
	binary.LittleEndian.PutUint16(h[12:], 4)
	binary.LittleEndian.PutUint16(h[14:], 16)
	binary.LittleEndian.PutUint16(h[16:], 22)
	binary.LittleEndian.PutUint16(h[18:], 16) // wValidBitsPerSample
	binary.LittleEndian.PutUint32(h[20:], 0x3)
	binary.LittleEndian.PutUint32(h[24:], 1) // SubFormat.Data1 = KSDATAFORMAT_SUBTYPE_PCM
	h[32] = 0x80
	af, err := ParseFormat(h)
	if err != nil {
		t.Fatal(err)
	}
	if af.Channels != 2 || af.SampleRate != 48000 || af.Bits != 16 || af.IsFloat || af.BytesPerSample != 2 {
		t.Fatalf("parsed = %+v", af)
	}
}

func TestParseFormatExtensible24In32(t *testing.T) {
	// 常见声卡格式：24-bit 有效位存放在 32 位容器（EXTENSIBLE PCM 48k 立体声）
	h := make([]byte, 40)
	binary.LittleEndian.PutUint16(h[0:], 0xFFFE)
	binary.LittleEndian.PutUint16(h[2:], 2)
	binary.LittleEndian.PutUint32(h[4:], 48000)
	binary.LittleEndian.PutUint32(h[8:], 48000*2*4)
	binary.LittleEndian.PutUint16(h[12:], 8)
	binary.LittleEndian.PutUint16(h[14:], 32)
	binary.LittleEndian.PutUint16(h[16:], 22)
	binary.LittleEndian.PutUint16(h[18:], 24) // wValidBitsPerSample = 24
	binary.LittleEndian.PutUint32(h[20:], 0x3)
	binary.LittleEndian.PutUint32(h[24:], 1) // SubFormat.Data1 = KSDATAFORMAT_SUBTYPE_PCM
	h[32] = 0x80
	af, err := ParseFormat(h)
	if err != nil {
		t.Fatal(err)
	}
	if af.Channels != 2 || af.SampleRate != 48000 || af.Bits != 24 || af.IsFloat || af.BytesPerSample != 4 {
		t.Fatalf("parsed = %+v", af)
	}
}

func TestParseFormatBad(t *testing.T) {
	if _, err := ParseFormat([]byte{0, 0}); err == nil {
		t.Fatal("short header should fail")
	}
	h := make([]byte, 18)
	binary.LittleEndian.PutUint16(h[0:], 99) // 未知 tag
	if _, err := ParseFormat(h); err == nil {
		t.Fatal("unknown tag should fail")
	}
	// EXTENSIBLE 头过短（cbSize 不足 22 / 不足 40 字节）
	h2 := make([]byte, 18)
	binary.LittleEndian.PutUint16(h2[0:], 0xFFFE)
	binary.LittleEndian.PutUint16(h2[2:], 1)
	binary.LittleEndian.PutUint32(h2[4:], 48000)
	binary.LittleEndian.PutUint16(h2[12:], 2)
	binary.LittleEndian.PutUint16(h2[14:], 16)
	binary.LittleEndian.PutUint16(h2[16:], 22)
	if _, err := ParseFormat(h2); err == nil {
		t.Fatal("short extensible header should fail")
	}
	// 未知 SubFormat.Data1
	h3 := make([]byte, 40)
	binary.LittleEndian.PutUint16(h3[0:], 0xFFFE)
	binary.LittleEndian.PutUint16(h3[2:], 1)
	binary.LittleEndian.PutUint32(h3[4:], 48000)
	binary.LittleEndian.PutUint16(h3[12:], 2)
	binary.LittleEndian.PutUint16(h3[14:], 16)
	binary.LittleEndian.PutUint16(h3[16:], 22)
	binary.LittleEndian.PutUint32(h3[24:], 0xDEADBEEF)
	if _, err := ParseFormat(h3); err == nil {
		t.Fatal("unknown subformat should fail")
	}
}

func TestConverterEndToEnd(t *testing.T) {
	// 48k float32 立体声 → 16k mono PCM16
	af := AudioFormat{Channels: 2, SampleRate: 48000, Bits: 32, IsFloat: true, BytesPerSample: 4}
	conv, err := NewConverter(af)
	if err != nil {
		t.Fatal(err)
	}
	// 左声道 1kHz 正弦，右声道静音；下混后幅度应为一半
	n := 48000 // 1 秒
	raw := make([]byte, n*af.FrameSize())
	for i := 0; i < n; i++ {
		v := float32(0.6 * math.Sin(2*math.Pi*1000*float64(i)/48000))
		binary.LittleEndian.PutUint32(raw[i*8:], math.Float32bits(v))
		binary.LittleEndian.PutUint32(raw[i*8+4:], math.Float32bits(0))
	}
	pcm := conv.Push(raw)
	pcm = append(pcm, conv.Flush()...)
	samples := int16Slice(pcm)
	if len(samples) < 15900 || len(samples) > 16100 {
		t.Fatalf("samples = %d, want ~16000", len(samples))
	}
	freq := dominantFreq(16000, samples)
	if math.Abs(freq-1000) > 15 {
		t.Fatalf("freq = %.1f, want ~1000", freq)
	}
	peak := 0.0
	for _, s := range samples {
		if a := math.Abs(float64(s) / 32767); a > peak {
			peak = a
		}
	}
	if peak < 0.2 || peak > 0.35 {
		t.Fatalf("peak = %.3f, want ~0.3 (0.6 下混一半)", peak)
	}
}

func TestRingCapacityConstants(t *testing.T) {
	if RingCapacitySec < 60 {
		t.Fatalf("ring capacity %ds < 60s requirement", RingCapacitySec)
	}
	if RingCapacityBytes != BytesPerSec*RingCapacitySec {
		t.Fatal("capacity constant mismatch")
	}
}
