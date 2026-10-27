package applog

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRedactKeys(t *testing.T) {
	cases := []struct{ in, want string }{
		{`Authorization: Bearer sk-abcdef1234567890`, `Authorization: Bearer <redacted>`},
		{`"api_key":"sk-0123456789abcdef0123456789abcdef0123456789abcdef"`, `"api_key":"<redacted>"`},
		{`api_key=sk-abcdef123456`, `api_key=<redacted>`},
		{`"api_key":"sk-abc+def/ghi=jklmnopqrstuvwxyz"`, `"api_key":"<redacted>"`},
		{`api_key=Ab3+/xYz==wxyz1234567890`, `api_key=<redacted>`},
		{`Authorization: Bearer sk-a+b/c=d1234567890`, `Authorization: Bearer <redacted>`},
		{`password: Ab3+/xYz==wxyz123456`, `password: <redacted>`},
		{`secret: abcdefgh12345678`, `secret: <redacted>`},
		{`data:audio/wav;base64,UklGRuMAAABXQVZFZm10IBAAAAABAAEAQB8AAIA+AAACABAAZGF0YQ==`, `data:audio/wav;base64,<redacted 56 bytes>`},
		{`normal text 123`, `normal text 123`},
		{`base64,AAAA` + strings.Repeat("BB", 20) + `==`, `base64,<redacted 46 bytes>`},
	}
	for _, c := range cases {
		got := Redact(c.in)
		if got != c.want {
			t.Errorf("Redact(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if strings.Contains(Redact(`token sk-`+strings.Repeat("x", 40)), strings.Repeat("x", 40)) {
		t.Error("long token leaked")
	}
}

func TestRedactTruncatesLongLine(t *testing.T) {
	long := strings.Repeat("a", MaxLineLen+5000)
	got := Redact(long)
	if len(got) > MaxLineLen+len("...[truncated]") {
		t.Fatalf("not truncated: %d", len(got))
	}
	if !strings.HasSuffix(got, "...[truncated]") {
		t.Fatal("missing truncation marker")
	}
}

func TestRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	w, err := New(path, 1, 3) // 1MB、3 份
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	// 小块写入（低于 MaxLineLen，不被截断），共 ~3MB
	chunk := strings.Repeat("0123456789", 100) // 1KB
	for i := 0; i < 3000; i++ {
		if _, err := w.Write([]byte(chunk + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	// 应产生 app.log + app.log.1 + app.log.2（.3 被删除）
	for _, name := range []string{"app.log", "app.log.1", "app.log.2"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("missing %s: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "app.log.3")); err == nil {
		t.Error("app.log.3 should have been removed")
	}
	// 主文件不应超过上限太多（Windows 目录项大小可能滞后，用内容长度判断）
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > 1<<20+len(chunk)+1 {
		t.Errorf("log file too large: %d", len(data))
	}
	if len(data) == 0 {
		t.Error("log file empty")
	}
}

func TestClamp(t *testing.T) {
	if mb, n := Clamp(0, 0); mb != DefaultMaxMB || n != DefaultMaxFiles {
		t.Errorf("defaults: %d/%d", mb, n)
	}
	if mb, n := Clamp(500, 99); mb != 100 || n != 20 {
		t.Errorf("upper clamp: %d/%d", mb, n)
	}
	if mb, n := Clamp(2, 3); mb != 2 || n != 3 {
		t.Errorf("passthrough: %d/%d", mb, n)
	}
}

func TestRotateRenameFailureRecovers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	w, err := New(path, 1, 2) // 1MB、2 份
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	// 填到接近但不超过 1MB（避免填充阶段先触发轮转，确保后续 rotate 由 trigger 触发）
	chunk := strings.Repeat("0123456789", 100) // 1KB
	for i := 0; i < 1000; i++ {
		if _, err := w.Write([]byte(chunk + "\n")); err != nil {
			t.Fatal(err)
		}
	}

	// 制造 rename 失败：把目标 app.log.1 变成非空目录（Windows 上无法覆盖）
	blocker := filepath.Join(dir, "app.log.1")
	if err := os.Mkdir(blocker, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blocker, "x"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	// 触发轮转：Redact 会把单行截断到约 2KB，需连续多次大行写入累计越过
	// 1MB 上限；轮转中的 rename 必然失败（目标 .1 是目录），首次失败即返回错误。
	triggered := false
	for i := 0; i < 60; i++ {
		if _, err := w.Write([]byte(strings.Repeat("T", 3000) + "\n")); err != nil {
			triggered = true
			break
		}
	}
	if !triggered {
		t.Fatal("expected error from failed rotate")
	}
	// 失败后句柄必须已重新打开，不能停留在关闭状态
	w.mu.Lock()
	reopened := w.f != nil
	w.mu.Unlock()
	if !reopened {
		t.Fatal("writer handle not reopened after failed rotate")
	}

	// 清除障碍后日志必须恢复可用
	if err := os.RemoveAll(blocker); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("after recovery\n")); err != nil {
		t.Fatalf("write after recovery: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "after recovery") {
		t.Fatal("log not recovered after failed rotate")
	}
}

func TestWriterRedacts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	w, err := New(path, 5, 5)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	secret := "sk-secretkey1234567890"
	fmt.Fprintf(w, "api_key=%s\n", secret)
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), secret) {
		t.Fatal("secret leaked into log file")
	}
}
