//go:build windows

package injector

import (
	"strings"
	"sync"
	"testing"
	"unsafe"
)

// fakeInjector 记录每次注入的事件批次，不触碰真实桌面。
type fakeInjector struct {
	mu     sync.Mutex
	chunks [][]input
}

func (f *fakeInjector) inject(events []input) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := make([]input, len(events))
	copy(cp, events)
	f.chunks = append(f.chunks, cp)
	return nil
}

func (f *fakeInjector) totalEvents() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.chunks {
		n += len(c)
	}
	return n
}

// useFakeInjector 把硬件注入替换为假实现，测试结束自动恢复。
func useFakeInjector(t *testing.T, f *fakeInjector) {
	t.Helper()
	old := injectFn
	injectFn = f.inject
	t.Cleanup(func() { injectFn = old })
}

// 中文与非 BMP 字符（emoji）必须编码为正确的 UTF-16 序列，
// 每个码元一对 KEYEVENTF_UNICODE down/up 事件，wVk 必须为 0。
func TestBuildEventsChineseAndSurrogatePair(t *testing.T) {
	// "你好😀"：0x4F60, 0x597D, 0xD83D(高代理), 0xDE00(低代理)
	events := buildEvents("你好😀")
	wantUnits := []uint16{0x4F60, 0x597D, 0xD83D, 0xDE00}
	if len(events) != len(wantUnits)*2 {
		t.Fatalf("events = %d, want %d", len(events), len(wantUnits)*2)
	}
	for i, u := range wantUnits {
		down, up := events[2*i], events[2*i+1]
		if down.typ != inputKeyboard || up.typ != inputKeyboard {
			t.Errorf("unit %d: type = %d/%d, want %d", i, down.typ, up.typ, inputKeyboard)
		}
		if down.ki.wScan != u || up.ki.wScan != u {
			t.Errorf("unit %d: wScan = %#x/%#x, want %#x", i, down.ki.wScan, up.ki.wScan, u)
		}
		if down.ki.wVk != 0 || up.ki.wVk != 0 {
			t.Errorf("unit %d: wVk = %#x/%#x, want 0", i, down.ki.wVk, up.ki.wVk)
		}
		if down.ki.dwFlags != keyeventfUnicode {
			t.Errorf("unit %d: down flags = %#x, want KEYEVENTF_UNICODE", i, down.ki.dwFlags)
		}
		if up.ki.dwFlags != keyeventfUnicode|keyeventfKeyup {
			t.Errorf("unit %d: up flags = %#x, want UNICODE|KEYUP", i, up.ki.dwFlags)
		}
	}
}

// CRLF 只产生一次 Enter，独立 LF 也映射为 Enter。
func TestBuildEventsNewlines(t *testing.T) {
	events := buildEvents("a\r\nb\nc")
	var enters int
	runes := 0
	for _, e := range events {
		if e.ki.wVk == vkReturn && e.ki.dwFlags == 0 { // 仅统计 Enter keydown
			enters++
		} else if e.ki.wScan != 0 && e.ki.dwFlags == keyeventfUnicode {
			runes++
		}
	}
	if enters != 2 { // "a\r\nb\nc"：CRLF 一次 + 独立 LF 一次
		t.Errorf("enters = %d, want 2", enters)
	}
	if runes != 3 { // a, b, c（仅统计 keydown，up 事件不计）
		t.Errorf("unicode runes = %d, want 3", runes)
	}
	// Enter 事件必须是 keydown/keyup 成对、无 UNICODE 标志。
	for i := 0; i < len(events); i += 2 {
		if events[i].ki.wVk == vkReturn {
			if events[i].ki.dwFlags != 0 || events[i+1].ki.dwFlags != keyeventfKeyup {
				t.Errorf("enter pair flags = %#x/%#x", events[i].ki.dwFlags, events[i+1].ki.dwFlags)
			}
		}
	}
}

// 空文本不产生任何事件。
func TestPasteEmptyText(t *testing.T) {
	f := &fakeInjector{}
	useFakeInjector(t, f)
	if err := Paste(""); err != nil {
		t.Fatal(err)
	}
	if f.totalEvents() != 0 {
		t.Fatalf("empty text produced %d events", f.totalEvents())
	}
}

// 超过单批容量（32 字符 = 64 事件）时按 maxEventsPerCall 分批，
// 每批不超过上限，事件总数与顺序完整。
func TestPasteBatching(t *testing.T) {
	f := &fakeInjector{}
	useFakeInjector(t, f)
	text := strings.Repeat("中", 100) // 100 字符 = 200 事件
	if err := Paste(text); err != nil {
		t.Fatal(err)
	}
	if f.totalEvents() != 200 {
		t.Fatalf("total events = %d, want 200", f.totalEvents())
	}
	for i, c := range f.chunks {
		if len(c) > maxEventsPerCall {
			t.Errorf("chunk %d has %d events, max %d", i, len(c), maxEventsPerCall)
		}
		if len(c)%2 != 0 {
			t.Errorf("chunk %d has odd length %d", i, len(c))
		}
	}
	// 期望 64/64/64/8 四批；每批内部码元必须连续（同源文本）。
	wantChunks := []int{64, 64, 64, 8}
	if len(f.chunks) != len(wantChunks) {
		t.Fatalf("chunks = %d, want %d", len(f.chunks), len(wantChunks))
	}
	for i, w := range wantChunks {
		if len(f.chunks[i]) != w {
			t.Errorf("chunk %d len = %d, want %d", i, len(f.chunks[i]), w)
		}
	}
}

// INPUT 结构布局必须与 Windows SDK 一致：amd64/arm64 下
// DWORD type + 4 字节对齐填充 + 32 字节联合 = 40 字节，
// KEYBDINPUT 从偏移 8 开始且本身为 24 字节。
// 任何布局偏差都会让 SendInput 的 cbSize 与真实结构不符，导致注入失败。
func TestInputStructLayout(t *testing.T) {
	if sz := unsafe.Sizeof(keyboardInput{}); sz != 24 {
		t.Errorf("Sizeof(keyboardInput) = %d, want 24", sz)
	}
	if off := unsafe.Offsetof(input{}.ki); off != 8 {
		t.Errorf("Offsetof(input.ki) = %d, want 8", off)
	}
	if sz := unsafe.Sizeof(input{}); sz != 40 {
		t.Errorf("Sizeof(input) = %d, want 40", sz)
	}
}

// 31 个 BMP 字符 + emoji + 后续字符：批次边界恰落在代理对中间时
// 必须前移，保证高/低代理在同一批（同一次 SendInput），
// 且每批事件数不超过 maxEventsPerCall。
func TestPasteSurrogatePairNotSplitAcrossBatches(t *testing.T) {
	f := &fakeInjector{}
	useFakeInjector(t, f)
	// 31 BMP + 代理对（2 码元）+ 1 BMP = 34 码元 = 68 事件。
	text := strings.Repeat("中", 31) + "😀" + "X"
	if err := Paste(text); err != nil {
		t.Fatal(err)
	}
	if f.totalEvents() != 68 {
		t.Fatalf("total events = %d, want 68", f.totalEvents())
	}
	for i, c := range f.chunks {
		if len(c) > maxEventsPerCall {
			t.Errorf("chunk %d has %d events, max %d", i, len(c), maxEventsPerCall)
		}
	}
	// 期望两批：31 码元（62 事件）+ 3 码元（6 事件，含整个代理对与 X）。
	wantChunks := []int{62, 6}
	if len(f.chunks) != len(wantChunks) {
		t.Fatalf("chunks = %d, want %d", len(f.chunks), len(wantChunks))
	}
	for i, w := range wantChunks {
		if len(f.chunks[i]) != w {
			t.Errorf("chunk %d len = %d, want %d", i, len(f.chunks[i]), w)
		}
	}
	// 高代理 0xD83D 与低代理 0xDE00 必须出现在同一批。
	hiBatch, loBatch := -1, -1
	for i, c := range f.chunks {
		for _, e := range c {
			switch e.ki.wScan {
			case 0xD83D:
				hiBatch = i
			case 0xDE00:
				loBatch = i
			}
		}
	}
	if hiBatch == -1 || loBatch == -1 {
		t.Fatalf("surrogate units not found (hi=%d lo=%d)", hiBatch, loBatch)
	}
	if hiBatch != loBatch {
		t.Errorf("high surrogate in batch %d, low surrogate in batch %d; must be same batch", hiBatch, loBatch)
	}
}

// 并发注入由 mutex 串行化：任一事件批次内不得混入两条文本的字符。
func TestPasteConcurrentNoInterleaving(t *testing.T) {
	f := &fakeInjector{}
	useFakeInjector(t, f)
	textA := strings.Repeat("A", 40) // 0x41
	textB := strings.Repeat("B", 40) // 0x42
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); _ = Paste(textA) }()
		go func() { defer wg.Done(); _ = Paste(textB) }()
	}
	wg.Wait()
	if f.totalEvents() != 8*40*2*2 {
		t.Fatalf("total events = %d", f.totalEvents())
	}
	for i, c := range f.chunks {
		seen := make(map[uint16]bool)
		for _, e := range c {
			seen[e.ki.wScan] = true
		}
		if len(seen) > 1 {
			t.Errorf("chunk %d mixes units %v (interleaving)", i, seen)
		}
	}
}

// 注入失败（模拟 SendInput 返回数量不足）必须向上返回错误。
func TestPastePropagatesInjectError(t *testing.T) {
	old := injectFn
	injectFn = func(events []input) error {
		return &injectError{}
	}
	t.Cleanup(func() { injectFn = old })
	if err := Paste("x"); err == nil {
		t.Fatal("expected error from injectFn")
	}
}

type injectError struct{}

func (*injectError) Error() string { return "inject failed" }
