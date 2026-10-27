package recorder

// winmmDoneTracker 跟踪 WinMM 驱动缓冲的 WHDR_DONE 段消费状态，
// 保证每个驱动完成的缓冲段恰好被消费（写入 ring）一次：
//   - 未 done 的缓冲一律不消费（禁止提前读取 BytesRecorded）；
//   - done 后只消费一次，重新入队（Recycle）前重复观察 done 不会再次消费；
//   - Recycle 仅在缓冲成功重新交给驱动（waveInAddBuffer 返回 0）后调用，
//     使下一个 done 段可被消费；重新入队失败时引擎直接终止且不调用 Recycle。
//
// Flags 的 WHDR_DONE/WHDR_INQUEUE 由驱动维护（引擎只读观察、不清零），
// BytesRecorded 由引擎在重新入队前清零；header 在初始化时 Prepare 一次，
// 循环中不重复 Unprepare/Prepare。与平台无关，便于单测（见 winmm_segments_test.go）。
type winmmDoneTracker struct {
	done     []bool // 最近一次观察到的 WHDR_DONE 状态
	consumed []bool // 当前 done 段是否已被消费
}

func newWinMMDoneTracker(n int) *winmmDoneTracker {
	return &winmmDoneTracker{
		done:     make([]bool, n),
		consumed: make([]bool, n),
	}
}

// Observe 记录缓冲 i 的最新 done 状态；返回该缓冲当前是否应消费
// （done 且尚未消费）。未 done 的缓冲恒返回 false。
func (t *winmmDoneTracker) Observe(i int, done bool) bool {
	t.done[i] = done
	if !done || t.consumed[i] {
		return false
	}
	t.consumed[i] = true
	return true
}

// Recycle 在缓冲成功重新入队（waveInAddBuffer 成功）后调用，允许下一个 done 段被消费。
func (t *winmmDoneTracker) Recycle(i int) {
	t.done[i] = false
	t.consumed[i] = false
}
