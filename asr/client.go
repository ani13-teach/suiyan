package asr

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"suiyan/applog"
	"suiyan/config"
)

type Client struct {
	http *http.Client
}

func NewClient() *Client {
	return &Client{http: &http.Client{Timeout: 90 * time.Second}}
}

func (c *Client) Transcribe(ctx context.Context, p config.Provider, audio []byte, mimeType, language string) (string, error) {
	if p.Type == config.TencentRealtime {
		return "", fmt.Errorf("腾讯实时识别需要流式录音")
	}
	if len(audio) == 0 {
		return "", fmt.Errorf("audio is empty")
	}
	if p.BaseURL == "" || p.APIKey == "" || p.Model == "" {
		return "", fmt.Errorf("provider is incomplete")
	}
	switch p.Type {
	case config.ChatCompletions:
		return c.chatCompletions(ctx, p, audio, mimeType, language)
	case config.AudioTranscriptions:
		return c.audioTranscriptions(ctx, p, audio, mimeType, language)
	case config.SyncTranscribe:
		return c.syncTranscribe(ctx, p, audio)
	default:
		return "", fmt.Errorf("unsupported provider type: %s", p.Type)
	}
}

type chatRequest struct {
	Model      string        `json:"model"`
	Messages   []chatMessage `json:"messages"`
	ASROptions asrOptions    `json:"asr_options,omitempty"`
	Stream     bool          `json:"stream"`
}

type chatMessage struct {
	Role    string      `json:"role"`
	Content []audioPart `json:"content"`
}

type audioPart struct {
	Type       string     `json:"type"`
	InputAudio inputAudio `json:"input_audio"`
}

type inputAudio struct {
	Data string `json:"data"`
}

type asrOptions struct {
	Language string `json:"language,omitempty"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
}

func (c *Client) chatCompletions(ctx context.Context, p config.Provider, audio []byte, mimeType, language string) (string, error) {
	encoded := base64.StdEncoding.EncodeToString(audio)
	body := chatRequest{
		Model: p.Model,
		Messages: []chatMessage{{Role: "user", Content: []audioPart{{
			Type: "input_audio", InputAudio: inputAudio{Data: "data:" + mimeType + ";base64," + encoded},
		}}}},
		ASROptions: asrOptions{Language: language},
	}
	data, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	endpoint := strings.TrimRight(p.BaseURL, "/") + "/chat/completions"
	var response chatResponse
	if err := c.postJSON(ctx, endpoint, p.APIKey, data, &response); err != nil {
		return "", err
	}
	if len(response.Choices) == 0 {
		return "", fmt.Errorf("ASR response has no choices")
	}
	return strings.TrimSpace(response.Choices[0].Message.Content), nil
}

// maxErrorExcerpt 错误信息中携带的响应正文摘录最大长度（固定上限，已脱敏）。
const maxErrorExcerpt = 160

// maxVendorCodeLen 供应商错误 code 写入错误信息前的最大长度。
const maxVendorCodeLen = 64

// vendorCodeRe 供应商错误 code 允许的安全字符集：字母数字与 . _ : -
// （真实 API Key 常含 + / = 或空格等字符，会被此规则拒绝而不写入错误）。
var vendorCodeRe = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`)

// apiErrorBody 用于安全解析供应商错误响应中的 code 字段。
// 原始响应正文可能回显敏感信息（如 API key），绝不整体进入错误/日志。
type apiErrorBody struct {
	Error struct {
		Code string `json:"code"`
	} `json:"error"`
}

// sanitizeVendorCode 清洗供应商错误 code：先整体脱敏，再截断到 64 字符，
// 且只接受安全字符集 [A-Za-z0-9._:-]；任一环节不满足则返回空串（不写入错误）。
func sanitizeVendorCode(code string) string {
	code = applog.Redact(code)
	if len(code) > maxVendorCodeLen {
		code = code[:maxVendorCodeLen]
	}
	if !vendorCodeRe.MatchString(code) {
		return ""
	}
	return code
}

// httpError 构造不含原始响应正文的 HTTP 错误：
// 保留 HTTP status、可安全解析的供应商错误 code，以及固定长度的脱敏摘录
// （先整体脱敏再截断，保证摘录不含敏感信息）。
func httpError(resp *http.Response, body []byte) error {
	status := fmt.Sprintf("HTTP %d", resp.StatusCode)
	if resp.Status != "" {
		status = resp.Status
	}
	var ae apiErrorBody
	if err := json.Unmarshal(body, &ae); err == nil && ae.Error.Code != "" {
		if code := sanitizeVendorCode(ae.Error.Code); code != "" {
			return fmt.Errorf("ASR %s: vendor code %q", status, code)
		}
	}
	excerpt := applog.Redact(string(body))
	if len(excerpt) > maxErrorExcerpt {
		excerpt = excerpt[:maxErrorExcerpt]
	}
	return fmt.Errorf("ASR %s: %s", status, excerpt)
}

func (c *Client) audioTranscriptions(ctx context.Context, p config.Provider, audio []byte, mimeType, language string) (string, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	filename := "recording.wav"
	if mimeType == "audio/mpeg" {
		filename = "recording.mp3"
	}
	file, err := mw.CreateFormFile("file", filename)
	if err != nil {
		return "", err
	}
	if _, err := file.Write(audio); err != nil {
		return "", err
	}
	_ = mw.WriteField("model", p.Model)
	if language != "" && language != "auto" {
		_ = mw.WriteField("language", language)
	}
	if err := mw.Close(); err != nil {
		return "", err
	}
	endpoint := strings.TrimRight(p.BaseURL, "/") + "/audio/transcriptions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &buf)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+p.APIKey)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", httpError(resp, responseBody)
	}
	var result struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(responseBody, &result); err != nil {
		return "", err
	}
	return strings.TrimSpace(result.Text), nil
}

// syncTranscribe sends base64 WAV audio as JSON to a sync transcription endpoint
// (e.g. Tencent Hunyuan Hy ASR) and reads output.text, mirroring the
// Fcitx5 MiMo ASR input method's Hunyuan implementation.
type syncTranscribeRequest struct {
	Model             string `json:"model"`
	Data              string `json:"data"`
	VoiceEncodeFormat string `json:"voice_encode_format"`
}

func (c *Client) syncTranscribe(ctx context.Context, p config.Provider, audio []byte) (string, error) {
	body := syncTranscribeRequest{
		Model:             p.Model,
		Data:              base64.StdEncoding.EncodeToString(audio),
		VoiceEncodeFormat: "wav",
	}
	data, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	endpoint := strings.TrimRight(p.BaseURL, "/") + "/wand/asrproxy/sync_transcribe"
	var result struct {
		Output struct {
			Text string `json:"text"`
		} `json:"output"`
	}
	if err := c.postJSON(ctx, endpoint, p.APIKey, data, &result); err != nil {
		return "", err
	}
	return strings.TrimSpace(result.Output.Text), nil
}

func (c *Client) postJSON(ctx context.Context, endpoint, apiKey string, data []byte, result any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return httpError(resp, responseBody)
	}
	if err := json.Unmarshal(responseBody, result); err != nil {
		return err
	}
	return nil
}

func Endpoint(base string, parts ...string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	u.Path = path.Join(append([]string{u.Path}, parts...)...)
	return u.String(), nil
}
