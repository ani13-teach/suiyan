// Package applog 提供按大小轮转、密钥脱敏、长行截断的文件日志。
package applog

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

const (
	DefaultMaxMB    = 5
	DefaultMaxFiles = 5
	// MaxLineLen 单行最大长度，超过部分截断（ASR 错误响应可能非常长）。
	MaxLineLen = 2048
)

var (
	bearerRe = regexp.MustCompile(`(?i)(bearer\s+)[a-z0-9._\-+/=]{8,}`)
	// 兼容 `"api_key":"..."`（键名带引号）与 `api_key=...` 两种写法；
	// 值字符集覆盖 + / = 等常见 API Key 字符（base64 风格 key 同样脱敏）。
	keyRe    = regexp.MustCompile(`(?i)((?:api[_-]?key|authorization|secret|token|password)["']?\s*(?:[:=]|\s)\s*["']?)[a-z0-9._\-+/=]{8,}`)
	base64Re = regexp.MustCompile(`(data:audio[^,]{0,40},|base64,)[a-zA-Z0-9+/]{32,}={0,2}`)
)

// Redact 脱敏日志行中的密钥与 base64 音频载荷，并截断超长行。
func Redact(s string) string {
	s = bearerRe.ReplaceAllString(s, "${1}<redacted>")
	s = keyRe.ReplaceAllString(s, "${1}<redacted>")
	s = base64Re.ReplaceAllStringFunc(s, func(m string) string {
		idx := strings.Index(m, ",")
		if idx < 0 {
			return m[:16] + "...<redacted base64>"
		}
		return m[:idx+1] + "<redacted " + fmt.Sprintf("%d", len(m)-idx-1) + " bytes>"
	})
	if len(s) > MaxLineLen {
		s = s[:MaxLineLen] + "...[truncated]"
	}
	return s
}

// Writer 是带轮转与脱敏的 io.Writer（用于 log.SetOutput）。
type Writer struct {
	mu       sync.Mutex
	path     string
	maxBytes int64
	maxFiles int
	f        *os.File
	size     int64
}

// New 打开（或创建）日志文件。maxMB/maxFiles 会先经 Clamp 归一化。
func New(path string, maxMB, maxFiles int) (*Writer, error) {
	maxMB, maxFiles = Clamp(maxMB, maxFiles)
	w := &Writer{path: path, maxBytes: int64(maxMB) << 20, maxFiles: maxFiles}
	if err := w.open(); err != nil {
		return nil, err
	}
	return w, nil
}

// Clamp 把轮转参数限制在合理范围。
func Clamp(maxMB, maxFiles int) (int, int) {
	if maxMB < 1 {
		maxMB = DefaultMaxMB
	}
	if maxMB > 100 {
		maxMB = 100
	}
	if maxFiles < 1 {
		maxFiles = DefaultMaxFiles
	}
	if maxFiles > 20 {
		maxFiles = 20
	}
	return maxMB, maxFiles
}

func (w *Writer) open() error {
	if err := os.MkdirAll(filepath.Dir(w.path), 0755); err != nil {
		return err
	}
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	w.f = f
	w.size = info.Size()
	return nil
}

// Write 实现 io.Writer：写入前轮转检查，内容经 Redact。
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		// 上次轮转失败后句柄可能已关闭：重新打开，避免日志永久失效
		if err := w.open(); err != nil {
			return 0, err
		}
	}
	s := Redact(string(p))
	data := []byte(s)
	if w.size+int64(len(data)) > w.maxBytes && w.size > 0 {
		if err := w.rotate(); err != nil {
			return 0, err
		}
	}
	n, err := w.f.Write(data)
	w.size += int64(n)
	return len(p), err // 对外报告原始长度，避免上层误判
}

func (w *Writer) rotate() error {
	if w.f != nil {
		if err := w.f.Close(); err != nil {
			return err
		}
	}
	// 旧文件后移：.N-1 → .N
	last := w.path + fmt.Sprintf(".%d", w.maxFiles-1)
	_ = os.Remove(last)
	for i := w.maxFiles - 2; i >= 1; i-- {
		src := w.path + fmt.Sprintf(".%d", i)
		if _, err := os.Stat(src); err == nil {
			if err := os.Rename(src, w.path+fmt.Sprintf(".%d", i+1)); err != nil {
				return w.recoverFromRotateError(fmt.Errorf("rotate shift %s: %w", src, err))
			}
		}
	}
	if _, err := os.Stat(w.path); err == nil {
		if err := os.Rename(w.path, w.path+".1"); err != nil {
			return w.recoverFromRotateError(fmt.Errorf("rotate rename %s: %w", w.path, err))
		}
	}
	return w.open()
}

// recoverFromRotateError 在轮转 rename 失败后重新打开可写句柄并返回原始错误，
// 保证后续 Write 仍可写入，而不是永久写向已关闭的句柄。
func (w *Writer) recoverFromRotateError(err error) error {
	if rerr := w.open(); rerr != nil {
		return fmt.Errorf("%v (reopen failed: %v)", err, rerr)
	}
	return err
}

// Close 关闭日志文件。
func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return nil
	}
	err := w.f.Close()
	w.f = nil
	return err
}
