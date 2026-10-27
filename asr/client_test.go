package asr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mimo-voice/config"
)

func testProvider(srv *httptest.Server) config.Provider {
	return config.Provider{
		Name:    "test",
		Type:    config.ChatCompletions,
		BaseURL: srv.URL,
		APIKey:  "sk-test-key-123456",
		Model:   "m",
	}
}

func TestChatCompletionsSuccess(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if r.URL.Path != "/chat/completions" {
			t.Errorf("path = %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"content": "  你好世界  "}}},
		})
	}))
	defer srv.Close()

	c := NewClient()
	text, err := c.Transcribe(context.Background(), testProvider(srv), []byte("RIFF...."), "audio/wav", "auto")
	if err != nil {
		t.Fatal(err)
	}
	if text != "你好世界" {
		t.Fatalf("text = %q", text)
	}
	if gotAuth != "Bearer sk-test-key-123456" {
		t.Fatalf("auth header = %q", gotAuth)
	}
}

// 错误响应正文疑似回显密钥：不得整体进入错误信息；
// 保留 HTTP status 与供应商错误 code。
func TestHTTPErrorKeepsStatusAndCode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		w.Write([]byte(`{"error":{"code":"invalid_api_key","message":"bad key sk-super-secret-abcdef123456"}}`))
	}))
	defer srv.Close()

	c := NewClient()
	_, err := c.Transcribe(context.Background(), testProvider(srv), []byte("x"), "audio/wav", "auto")
	if err == nil {
		t.Fatal("expected error")
	}
	msg := err.Error()
	for _, want := range []string{"401", "invalid_api_key"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q missing %q", msg, want)
		}
	}
	if strings.Contains(msg, "sk-super-secret") || strings.Contains(msg, "bad key") {
		t.Errorf("raw response body leaked into error: %q", msg)
	}
}

// 无 code 时：正文摘录必须已脱敏且长度受限（固定上限）。
func TestHTTPErrorExcerptRedactedFixedLength(t *testing.T) {
	secret := strings.Repeat("sk-abcdefghijklmnopqrstuvwxyz012345", 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		w.Write([]byte(`{"error":{"message":"upstream failed, api_key=` + secret + `"}}`))
	}))
	defer srv.Close()

	c := NewClient()
	_, err := c.Transcribe(context.Background(), testProvider(srv), []byte("x"), "audio/wav", "auto")
	if err == nil {
		t.Fatal("expected error")
	}
	msg := err.Error()
	if strings.Contains(msg, secret) || strings.Contains(msg, "sk-abcdefghij") {
		t.Errorf("secret leaked into error: %q", msg)
	}
	if len(msg) > len("ASR HTTP 500 Internal Server Error: ")+maxErrorExcerpt+3 {
		t.Errorf("error length %d exceeds fixed cap", len(msg))
	}
}

// audio_transcriptions 路径同样不泄露原始响应正文。
func TestAudioTranscriptionsErrorRedacted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(429)
		w.Write([]byte(`{"error":{"code":"rate_limit_exceeded","message":"slow down, key sk-leak-abcdef123456"}}`))
	}))
	defer srv.Close()

	p := testProvider(srv)
	p.Type = config.AudioTranscriptions
	c := NewClient()
	_, err := c.Transcribe(context.Background(), p, []byte("RIFF"), "audio/wav", "auto")
	if err == nil {
		t.Fatal("expected error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "rate_limit_exceeded") {
		t.Errorf("vendor code missing: %q", msg)
	}
	if strings.Contains(msg, "sk-leak-abcdef123456") || strings.Contains(msg, "slow down") {
		t.Errorf("raw body leaked into error: %q", msg)
	}
}

// 超长 code：截断到 64 字符后再写入错误，完整 code 不得出现。
func TestSanitizeVendorCodeOverlong(t *testing.T) {
	code := strings.Repeat("a", 100)
	safe := sanitizeVendorCode(code)
	if safe != strings.Repeat("a", maxVendorCodeLen) {
		t.Fatalf("sanitized = %q, want 64 a's", safe)
	}
	if strings.Contains(safe, strings.Repeat("a", maxVendorCodeLen+1)) {
		t.Errorf("overlong code leaked: %q", safe)
	}
}

// API key 样式 code（含 base64 风格 + / = 字符）：不写入错误。
func TestSanitizeVendorCodeAPIKeyStyle(t *testing.T) {
	for _, code := range []string{
		"sk-abcdef1234567890+/=ghijkl",        // base64 风格 key 字符
		"Bearer sk-abcdef1234567890abcdefgh",  // 嵌入 Bearer 令牌（Redact 后含 <redacted>）
		"api_key=sk-abcdef1234567890abcdefgh", // 键值对样式（Redact 后含 <redacted>）
	} {
		if got := sanitizeVendorCode(code); got != "" {
			t.Errorf("code %q sanitized to %q, want empty", code, got)
		}
	}
}

// 特殊字符 code（空格、中文、HTML、非安全字符集）：不写入错误。
func TestSanitizeVendorCodeSpecialChars(t *testing.T) {
	for _, code := range []string{
		"bad code with spaces",
		"invalid_错误_code",
		"<script>alert(1)</script>",
		"quote\"injection\"",
		"tab\tnewline\ncode",
	} {
		if got := sanitizeVendorCode(code); got != "" {
			t.Errorf("code %q sanitized to %q, want empty", code, got)
		}
	}
}

// 合法 code（常见供应商错误标识）保留，且仅经 Redact 与截断。
func TestSanitizeVendorCodeValid(t *testing.T) {
	for _, code := range []string{
		"invalid_api_key",
		"rate_limit_exceeded",
		"ERR_INSUFFICIENT_QUOTA",
		"error.1234:code-x",
	} {
		if got := sanitizeVendorCode(code); got != code {
			t.Errorf("code %q sanitized to %q", code, got)
		}
	}
}

// httpError 层面：code 被拒绝时回退到脱敏摘录，且错误中不含原始 code。
func TestHTTPErrorRejectsUnsafeCode(t *testing.T) {
	// code 形如 Bearer 令牌：sanitize 拒绝；摘录层 Redact 也会抹掉原始令牌。
	body := []byte(`{"error":{"code":"Bearer sk-abcdef1234567890abcdefgh","message":"bad key"}}`)
	err := httpError(&http.Response{StatusCode: 401, Status: "401 Unauthorized"}, body)
	msg := err.Error()
	if strings.Contains(msg, "sk-abcdef1234567890") {
		t.Errorf("unsafe code leaked into error: %q", msg)
	}
	if !strings.Contains(msg, "401") {
		t.Errorf("status missing: %q", msg)
	}
}
