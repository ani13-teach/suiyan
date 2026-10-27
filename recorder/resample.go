package recorder

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// 输出目标格式：16kHz / mono / PCM16。
const (
	TargetSampleRate = 16000
	TargetChannels   = 1
	TargetBits       = 16
	// 环形缓冲容量对应的秒数；config 中 max_record_sec 会被 clamp 到此值以内。
	RingCapacitySec = 120
	// 每秒钟 PCM16 mono 字节数。
	BytesPerSec = TargetSampleRate * TargetChannels * TargetBits / 8
	// RingCapacityBytes 为环形缓冲总字节数。
	RingCapacityBytes = BytesPerSec * RingCapacitySec
)

// AudioFormat 描述 WASAPI 混音格式（可能为 WAVEFORMATEXTENSIBLE）。
type AudioFormat struct {
	Channels       int
	SampleRate     int
	Bits           int // 有效位深（8/16/24/32）
	IsFloat        bool
	BytesPerSample int // 每个采样在容器中的字节数（BlockAlign/Channels）
}

// FrameSize 返回一帧（全部声道）的字节数。
func (f AudioFormat) FrameSize() int { return f.Channels * f.BytesPerSample }

var errUnsupportedFormat = errors.New("unsupported audio format")

// ParseFormat 解析 WAVEFORMATEX / WAVEFORMATEXTENSIBLE 头（至少 18 字节）。
func ParseFormat(header []byte) (AudioFormat, error) {
	if len(header) < 18 {
		return AudioFormat{}, fmt.Errorf("%w: header too short (%d)", errUnsupportedFormat, len(header))
	}
	tag := binary.LittleEndian.Uint16(header[0:2])
	channels := int(binary.LittleEndian.Uint16(header[2:4]))
	rate := int(binary.LittleEndian.Uint32(header[4:8]))
	align := int(binary.LittleEndian.Uint16(header[12:14]))
	bits := int(binary.LittleEndian.Uint16(header[14:16]))
	cb := int(binary.LittleEndian.Uint16(header[16:18]))
	if channels <= 0 || rate <= 0 {
		return AudioFormat{}, fmt.Errorf("%w: channels=%d rate=%d", errUnsupportedFormat, channels, rate)
	}
	af := AudioFormat{Channels: channels, SampleRate: rate, Bits: bits}
	switch tag {
	case 1: // WAVE_FORMAT_PCM
		af.IsFloat = false
	case 3: // WAVE_FORMAT_IEEE_FLOAT
		af.IsFloat = true
	case 0xFFFE: // WAVE_FORMAT_EXTENSIBLE
		if cb < 22 || len(header) < 40 {
			return AudioFormat{}, fmt.Errorf("%w: extensible header too short", errUnsupportedFormat)
		}
		// WAVEFORMATEXTENSIBLE 真实二进制布局：
		//   [0:18]  WAVEFORMATEX
		//   [18:20] wValidBitsPerSample
		//   [20:24] dwChannelMask
		//   [24:28] SubFormat.Data1（KSDATAFORMAT_SUBTYPE_* 低 32 位）
		//   [28:40] SubFormat.Data2/Data3/Data4
		sub := binary.LittleEndian.Uint32(header[24:28]) // SubFormat.Data1
		switch sub {
		case 1: // KSDATAFORMAT_SUBTYPE_PCM
			af.IsFloat = false
		case 3: // KSDATAFORMAT_SUBTYPE_IEEE_FLOAT
			af.IsFloat = true
		default:
			return AudioFormat{}, fmt.Errorf("%w: extensible subformat 0x%x", errUnsupportedFormat, sub)
		}
		if valid := binary.LittleEndian.Uint16(header[18:20]); valid != 0 { // wValidBitsPerSample
			af.Bits = int(valid)
		}
	default:
		return AudioFormat{}, fmt.Errorf("%w: format tag 0x%x", errUnsupportedFormat, tag)
	}
	if align >= channels && align%channels == 0 {
		af.BytesPerSample = align / channels
	} else {
		af.BytesPerSample = (af.Bits + 7) / 8
	}
	if af.BytesPerSample <= 0 || af.BytesPerSample > 4 {
		return AudioFormat{}, fmt.Errorf("%w: bytes per sample %d", errUnsupportedFormat, af.BytesPerSample)
	}
	return af, nil
}

// sampleFloat 把帧中第 ch 个采样归一化为 [-1, 1]。
func (f AudioFormat) sampleFloat(frame []byte, ch int) float32 {
	off := ch * f.BytesPerSample
	b := frame[off : off+f.BytesPerSample]
	if f.IsFloat && f.BytesPerSample == 4 {
		return math.Float32frombits(binary.LittleEndian.Uint32(b))
	}
	switch f.Bits {
	case 8:
		return (float32(b[0]) - 128) / 128.0
	case 16:
		return float32(int16(binary.LittleEndian.Uint16(b))) / 32768.0
	case 24:
		var v int32
		if f.BytesPerSample == 4 {
			// 24-bit 左对齐存放在 32 位容器中
			v = int32(binary.LittleEndian.Uint32(b)) >> 8
		} else {
			v = int32(b[0]) | int32(b[1])<<8 | int32(b[2])<<16
			if v&0x800000 != 0 {
				v |= ^0xFFFFFF
			}
		}
		return float32(v) / 8388608.0
	case 32:
		return float32(int32(binary.LittleEndian.Uint32(b))) / 2147483648.0
	}
	return 0
}

// Resampler 把单声道 float 序列从 inRate 重采样到 outRate。
// 使用汉明窗 sinc 多相 FIR（每相位 48 抽头，256 相位），对 8k–96k 输入有效。
type Resampler struct {
	inRate  int
	outRate int
	step    float64 // 输入采样/输出采样
	taps    int
	fc      float64 // 归一化截止频率（相对输入采样率）
	table   [][]float32
	hist    []float32 // 输入历史（尾部为最新）
	pos     float64   // 下一个输出采样在输入流中的绝对位置
	totalIn int
}

const (
	resampleTaps    = 48
	resamplePhases  = 256
	resampleHistory = resampleTaps * 4
)

func NewResampler(inRate, outRate int) (*Resampler, error) {
	if inRate <= 0 || outRate <= 0 {
		return nil, errors.New("resampler: invalid rates")
	}
	r := &Resampler{inRate: inRate, outRate: outRate, taps: resampleTaps}
	r.step = float64(inRate) / float64(outRate)
	if inRate > outRate {
		r.fc = 0.5 * float64(outRate) / float64(inRate) * 0.92
	} else {
		r.fc = 0.46
	}
	r.table = make([][]float32, resamplePhases)
	half := r.taps / 2
	for p := 0; p < resamplePhases; p++ {
		frac := float64(p) / resamplePhases
		k := make([]float32, r.taps)
		for t := 0; t < r.taps; t++ {
			d := frac + float64(half-1-t) // 相对位置 pos - i
			k[t] = sincKernel(d, r.fc)
		}
		r.table[p] = k
	}
	return r, nil
}

func sincKernel(d, fc float64) float32 {
	x := 2 * fc * d
	var s float64
	if x == 0 {
		s = 1
	} else {
		s = math.Sin(math.Pi*x) / (math.Pi * x)
	}
	// 汉明窗，窗口覆盖 [-(taps/2), taps/2)
	w := 0.54 - 0.46*math.Cos(2*math.Pi*(d+float64(resampleTaps/2))/float64(resampleTaps))
	return float32(2 * fc * s * w)
}

// Process 送入一批输入采样，返回可产生的输出采样。
func (r *Resampler) Process(in []float32) []float32 {
	r.hist = append(r.hist, in...)
	r.totalIn += len(in)
	out := make([]float32, 0, len(in)*2+1)
	half := r.taps / 2
	// 需要输入采样索引 base..base+taps-1，其中 base = floor(pos)-half+1；
	// 右缘条件：base+taps-1 <= totalIn-1（严格，避免越界）。
	for r.pos+float64(half) < float64(r.totalIn) {
		base := int(math.Floor(r.pos)) - half + 1
		frac := r.pos - math.Floor(r.pos)
		phase := int(frac * resamplePhases)
		if phase >= resamplePhases {
			phase = resamplePhases - 1
		}
		k := r.table[phase]
		// 输入采样 base..base+taps-1 对应历史中的偏移
		histBase := r.totalIn - len(r.hist)
		off := base - histBase
		var acc float64
		for t := 0; t < r.taps; t++ {
			// 左缘（流开始处）不足的采样按零填充
			if off+t < 0 {
				continue
			}
			acc += float64(r.hist[off+t]) * float64(k[t])
		}
		out = append(out, float32(acc))
		r.pos += r.step
	}
	// 裁剪历史：只保留未来仍需要的采样（最旧需要的是 floor(pos)-half+1）
	keepFrom := int(math.Floor(r.pos)) - half + 1
	if keepFrom < 0 {
		keepFrom = 0
	}
	if drop := keepFrom - (r.totalIn - len(r.hist)); drop > 0 {
		if drop >= len(r.hist) {
			r.hist = nil
		} else {
			r.hist = r.hist[drop:]
		}
	}
	if len(r.hist) > resampleHistory {
		r.hist = r.hist[len(r.hist)-resampleHistory:]
	}
	return out
}

// Converter 把采集端的混音格式帧流转换为 16kHz mono PCM16。
type Converter struct {
	format  AudioFormat
	res     *Resampler
	scratch []float32
}

func NewConverter(format AudioFormat) (*Converter, error) {
	res, err := NewResampler(format.SampleRate, TargetSampleRate)
	if err != nil {
		return nil, err
	}
	return &Converter{format: format, res: res}, nil
}

// Push 送入任意长度的交错原始帧字节，返回 16kHz mono PCM16（可能为空）。
func (c *Converter) Push(raw []byte) []byte {
	fs := c.format.FrameSize()
	frames := len(raw) / fs
	if frames <= 0 {
		return nil
	}
	if cap(c.scratch) < frames {
		c.scratch = make([]float32, 0, frames)
	}
	mono := c.scratch[:0]
	for i := 0; i < frames; i++ {
		frame := raw[i*fs : (i+1)*fs]
		var acc float32
		for ch := 0; ch < c.format.Channels; ch++ {
			acc += c.format.sampleFloat(frame, ch)
		}
		mono = append(mono, acc/float32(c.format.Channels))
	}
	c.scratch = mono
	floats := c.res.Process(mono)
	return floatsToPCM16(floats)
}

// Flush 排空重采样器尾部（结束采集时调用一次）。
func (c *Converter) Flush() []byte {
	return floatsToPCM16(c.res.Process(nil))
}

func floatsToPCM16(in []float32) []byte {
	if len(in) == 0 {
		return nil
	}
	out := make([]byte, len(in)*2)
	for i, v := range in {
		s := v * 32767
		if s > 32767 {
			s = 32767
		} else if s < -32768 {
			s = -32768
		}
		u := int16(s)
		out[i*2] = byte(u)
		out[i*2+1] = byte(u >> 8)
	}
	return out
}
