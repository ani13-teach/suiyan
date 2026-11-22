package recorder

import (
	"encoding/binary"
	"math"
)

// Level 返回本次录音最近 50ms 的 RMS 音量，范围为 0 到 1。
func (r *Recorder) Level() float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || !r.recording {
		return 0
	}
	from := r.startMark
	total := r.ring.Total()
	const window = uint64(BytesPerSec / 20)
	if total > window && total-window > from {
		from = total - window
	}
	pcm := r.ring.Snapshot(from)
	var sum float64
	samples := len(pcm) / 2
	if samples == 0 {
		return 0
	}
	for i := 0; i+1 < len(pcm); i += 2 {
		v := float64(int16(binary.LittleEndian.Uint16(pcm[i:]))) / 32768
		sum += v * v
	}
	return math.Sqrt(sum / float64(samples))
}
