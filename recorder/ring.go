package recorder

import "sync"

// Ring 是 PCM16 mono 字节流的环形缓冲。
// 采集后端持续写入，录音只标记区间（写入总字节计数），不阻塞、不丢新数据（覆盖最旧）。
type Ring struct {
	mu    sync.Mutex
	buf   []byte
	total uint64 // 累计写入字节数（单调递增，永不回绕）
}

func NewRing(capacityBytes int) *Ring {
	if capacityBytes < 1 {
		capacityBytes = 16
	}
	return &Ring{buf: make([]byte, capacityBytes)}
}

func (r *Ring) Cap() int {
	return len(r.buf)
}

// Write 写入数据；容量不足时覆盖最旧数据，返回实际写入字节数（恒等于 len(p)）。
func (r *Ring) Write(p []byte) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := len(p)
	if n <= 0 {
		return 0
	}
	cap := len(r.buf)
	if n > cap {
		p = p[n-cap:]
		n = cap
	}
	pos := int(r.total % uint64(cap))
	first := cap - pos
	if n <= first {
		copy(r.buf[pos:pos+n], p)
	} else {
		copy(r.buf[pos:], p[:first])
		copy(r.buf, p[first:])
	}
	r.total += uint64(n)
	return n
}

// Total 返回累计写入字节数。
func (r *Ring) Total() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.total
}

// Snapshot 返回从绝对偏移 from（由 Total 标记）到当前的全部数据。
// 若区间长度超过容量，自动裁剪为最近 Cap() 字节。from 大于当前 Total 时返回空。
func (r *Ring) Snapshot(from uint64) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	if from >= r.total {
		return nil
	}
	start := from
	if r.total-start > uint64(len(r.buf)) {
		start = r.total - uint64(len(r.buf))
	}
	n := int(r.total - start)
	out := make([]byte, n)
	pos := int(start % uint64(len(r.buf)))
	first := len(r.buf) - pos
	if n <= first {
		copy(out, r.buf[pos:pos+n])
	} else {
		copy(out, r.buf[pos:])
		copy(out[first:], r.buf[:n-first])
	}
	return out
}
