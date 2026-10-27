package recorder

import "testing"

// 每个驱动完成的缓冲段恰好被消费（追加到 ring）一次：
// 未 done 不消费；done 只消费一次；重新入队后才能消费下一个段。
func TestWinMMDoneTrackerEachSegmentAppendedOnce(t *testing.T) {
	tr := newWinMMDoneTracker(2)
	appends := 0
	cycle := func(i int) {
		// 段完成前驱动可能先报告未 done：不得消费
		if tr.Observe(i, false) {
			t.Fatalf("buffer %d consumed before WHDR_DONE", i)
		}
		// done 后首次观察：消费
		if !tr.Observe(i, true) {
			t.Fatalf("buffer %d done segment not consumed", i)
		}
		appends++
		// 同一 done 段重复观察（如重新入队前再次轮询）：不得重复消费
		if tr.Observe(i, true) {
			t.Fatalf("buffer %d consumed twice for one segment", i)
		}
		// 重新入队后，下一个 done 段可再次消费
		tr.Recycle(i)
		if tr.Observe(i, false) {
			t.Fatalf("buffer %d consumed while not done after recycle", i)
		}
	}
	for seg := 0; seg < 3; seg++ {
		cycle(0)
		cycle(1)
	}
	if appends != 6 {
		t.Fatalf("appends = %d, want 6 (each segment exactly once)", appends)
	}
}

// 不重新入队时，反复出现的 done 一律拒绝（防完成后重复复制）。
func TestWinMMDoneTrackerNoRecycleNoDuplicateCopy(t *testing.T) {
	tr := newWinMMDoneTracker(1)
	if !tr.Observe(0, true) {
		t.Fatal("first done must be consumed")
	}
	for i := 0; i < 5; i++ {
		if tr.Observe(0, true) {
			t.Fatalf("iteration %d: duplicated append without recycle", i)
		}
	}
	// 未 done 的观察不得重置消费状态
	if tr.Observe(0, false) {
		t.Fatal("not-done observation must not consume")
	}
	if tr.Observe(0, true) {
		t.Fatal("stale done must not be consumed after not-done observation")
	}
	// 只有 Recycle 后才允许下一个段
	tr.Recycle(0)
	if !tr.Observe(0, true) {
		t.Fatal("post-recycle done must be consumed")
	}
}

// 模拟引擎循环中的重新入队失败：waveInAddBuffer 返回非零时引擎直接终止且
// 不调用 Recycle（缓冲仍归应用所有），已消费段后续反复出现 done 必须继续被
// 拒绝（防重复复制），直到下一次成功入队（Recycle）后才允许新段。
func TestWinMMDoneTrackerRequeueFailureNoRecycle(t *testing.T) {
	tr := newWinMMDoneTracker(1)
	if !tr.Observe(0, true) {
		t.Fatal("first done must be consumed")
	}
	// 重新入队失败：引擎返回错误，不调用 Recycle
	for i := 0; i < 5; i++ {
		if tr.Observe(0, true) {
			t.Fatalf("iteration %d: duplicated append after failed requeue", i)
		}
	}
	// 引擎终止前驱动可能把缓冲标记为未 done（如 Reset 收回），也不得消费
	if tr.Observe(0, false) {
		t.Fatal("not-done observation must not consume")
	}
	if tr.Observe(0, true) {
		t.Fatal("stale done must not be consumed after failed requeue")
	}
	// 下一次成功入队（Recycle）后才允许下一个段
	tr.Recycle(0)
	if !tr.Observe(0, true) {
		t.Fatal("post-recycle done must be consumed")
	}
}

// 多个缓冲互相独立：一个缓冲的消费状态不影响其他缓冲。
func TestWinMMDoneTrackerIndependentBuffers(t *testing.T) {
	tr := newWinMMDoneTracker(4)
	if !tr.Observe(1, true) {
		t.Fatal("buffer 1 done not consumed")
	}
	// 缓冲 3 未 done：不受缓冲 1 影响
	if tr.Observe(3, false) {
		t.Fatal("buffer 3 consumed while not done")
	}
	// 缓冲 1 未 Recycle：不得再次消费
	if tr.Observe(1, true) {
		t.Fatal("buffer 1 duplicated")
	}
	// 缓冲 2 与缓冲 1 状态无关
	if !tr.Observe(2, true) {
		t.Fatal("buffer 2 done not consumed")
	}
	tr.Recycle(1)
	if !tr.Observe(1, true) {
		t.Fatal("buffer 1 next segment not consumed after recycle")
	}
}
