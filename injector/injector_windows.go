//go:build windows

package injector

import (
	"fmt"
	"sync"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

var (
	user32    = syscall.NewLazyDLL("user32.dll")
	sendInput = user32.NewProc("SendInput")
)

const (
	// inputKeyboard 对应 INPUT 结构 type 字段的 INPUT_KEYBOARD。
	inputKeyboard = 1
	// keyeventfKeyup / keyeventfUnicode 对应 KEYBDINPUT.dwFlags 的
	// KEYEVENTF_KEYUP / KEYEVENTF_UNICODE。
	keyeventfKeyup   = 0x0002
	keyeventfUnicode = 0x0004
	// vkReturn 是 Enter 的虚拟键码（VK_RETURN）。
	vkReturn = 0x0D
	// batchSize 单次 SendInput 调用最多注入的字符数（每字符一对 down/up 事件）。
	batchSize = 32
	// maxEventsPerCall 单次 SendInput 调用最多的事件数。
	maxEventsPerCall = batchSize * 2
)

// input 对应 Windows INPUT 结构：DWORD type + 4 字节对齐填充 + 32 字节联合
// （KEYBDINPUT/MOUSEINPUT/HARDWAREINPUT 中最大者，取 MOUSEINPUT 的 32 字节），
// amd64/arm64 下恰好 40 字节，与 SendInput 的 cbSize 参数一致。
type input struct {
	typ          uint32
	padding      uint32
	ki           keyboardInput
	unionPadding [8]byte
}

// keyboardInput 对应 KEYBDINPUT 结构。
type keyboardInput struct {
	wVk         uint16
	wScan       uint16
	dwFlags     uint32
	time        uint32
	dwExtraInfo uintptr
}

// pasteMu 串行化整段文本注入，防止并发识别结果交错。
var pasteMu sync.Mutex

// injectFn 是向系统注入按键事件的实现，默认为 SendInput；
// 测试可替换为假实现，避免向真实桌面输入。
var injectFn = sendInputEvents

// Paste 用 KEYEVENTF_UNICODE 直接注入 UTF-16 文本：
// 完整支持中文与非 BMP 字符（代理对分高/低两条事件发送，且保证
// 同一代理对绝不会被拆到两次 SendInput 调用中），
// 不读取、不清空、不恢复剪贴板。
func Paste(text string) error {
	if text == "" {
		return nil
	}
	pasteMu.Lock()
	defer pasteMu.Unlock()
	events := buildEvents(text)
	start := 0
	for start < len(events) {
		end := start + maxEventsPerCall
		if end > len(events) {
			end = len(events)
		}
		// 批次边界调整：若本批最后一个码元是高代理、下一批第一个码元是
		// 低代理，则把边界前移一个码元（2 个事件），让整个代理对进入
		// 下一批，避免把 UTF-16 代理对拆到两次 SendInput。
		if end < len(events) &&
			events[end-1].ki.wScan >= 0xD800 && events[end-1].ki.wScan <= 0xDBFF &&
			events[end].ki.wScan >= 0xDC00 && events[end].ki.wScan <= 0xDFFF {
			end -= 2
		}
		if err := injectFn(events[start:end]); err != nil {
			return err
		}
		start = end
	}
	return nil
}

// buildEvents 把文本转换成 KEYEVENTF_UNICODE 注入事件序列：
// 每个 UTF-16 码元一对 keydown/keyup；CR/LF 映射为 Enter，避免被目标应用忽略。
func buildEvents(text string) []input {
	units := utf16.Encode([]rune(text))
	events := make([]input, 0, len(units)*2)
	for i, u := range units {
		switch u {
		case 0x0A:
			// 独立 LF：映射为 Enter；紧跟 CR 的 LF（CRLF）跳过，避免重复换行。
			if i > 0 && units[i-1] == 0x0D {
				continue
			}
			events = append(events, enterEvent(false), enterEvent(true))
		case 0x0D:
			events = append(events, enterEvent(false), enterEvent(true))
		default:
			events = append(events,
				input{typ: inputKeyboard, ki: keyboardInput{wScan: u, dwFlags: keyeventfUnicode}},
				input{typ: inputKeyboard, ki: keyboardInput{wScan: u, dwFlags: keyeventfUnicode | keyeventfKeyup}},
			)
		}
	}
	return events
}

func enterEvent(up bool) input {
	ki := keyboardInput{wVk: vkReturn}
	if up {
		ki.dwFlags = keyeventfKeyup
	}
	return input{typ: inputKeyboard, ki: ki}
}

// sendInputEvents 调用 SendInput 注入事件，并校验实际注入数量；
// 若实际注入数少于请求数（或为 0），返回错误。
func sendInputEvents(events []input) error {
	if len(events) == 0 {
		return nil
	}
	n, _, err := sendInput.Call(
		uintptr(len(events)),
		uintptr(unsafe.Pointer(&events[0])),
		unsafe.Sizeof(input{}),
	)
	if int(n) != len(events) {
		if e, ok := err.(syscall.Errno); ok && e != 0 {
			return fmt.Errorf("SendInput injected %d/%d events: %w", n, len(events), e)
		}
		return fmt.Errorf("SendInput injected %d/%d events", n, len(events))
	}
	return nil
}
