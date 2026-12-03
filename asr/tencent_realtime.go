package asr

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/gorilla/websocket"
	"suiyan/config"
)

const TencentFrameBytes = 6400 // 200 ms of 16 kHz mono PCM16, without a WAV header.

func ValidateTencentProvider(p config.Provider) error {
	if len(p.AppID) == 0 || p.AppID[0] == '0' || strings.IndexFunc(p.AppID, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return errors.New("请填写有效的腾讯云 AppId")
	}
	for _, value := range []string{p.SecretID, p.SecretKey} {
		if value == "" || strings.IndexFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
			return errors.New("请填写有效的腾讯云 SecretId 和 SecretKey")
		}
	}
	u, err := url.Parse(p.BaseURL)
	if err != nil || u.Scheme != "wss" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || p.Model == "" {
		return errors.New("请填写有效的实时接口地址和模型")
	}
	_, err = config.TencentHotwordList(p.Hotwords)
	return err
}

func tencentParameters(p config.Provider, timestamp int64, nonce, voiceID string) (map[string]string, error) {
	list, err := config.TencentHotwordList(p.Hotwords)
	if err != nil {
		return nil, err
	}
	params := map[string]string{
		"secretid": p.SecretID, "timestamp": strconv.FormatInt(timestamp, 10),
		"expired": strconv.FormatInt(timestamp+3600, 10), "nonce": nonce,
		"engine_model_type": p.Model, "voice_id": voiceID, "voice_format": "1",
	}
	if list != "" {
		params["hotword_list"] = list
	}
	return params, nil
}

// Sign raw, sorted values first; URL encoding belongs only to the transport URL.
func tencentSignedURL(p config.Provider, parameters map[string]string) (string, error) {
	u, err := url.Parse(p.BaseURL)
	if err != nil || u.Host == "" {
		return "", errors.New("实时接口地址无效")
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/" + p.AppID
	keys := make([]string, 0, len(parameters))
	for key := range parameters {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	query := url.Values{}
	for _, key := range keys {
		parts = append(parts, key+"="+parameters[key])
		query.Set(key, parameters[key])
	}
	mac := hmac.New(sha1.New, []byte(p.SecretKey))
	_, _ = mac.Write([]byte(u.Host + u.EscapedPath() + "?" + strings.Join(parts, "&")))
	query.Set("signature", base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	u.RawQuery = query.Encode()
	return u.String(), nil
}

type tencentResult struct {
	SliceType *int   `json:"slice_type"`
	Index     *int   `json:"index"`
	Text      string `json:"voice_text_str"`
}

type tencentProtocol struct {
	voiceID   string
	stable    map[int]bool
	ready     bool
	completed bool
}

// accept returns only committed sentences. Draft revisions never enter the target window.
func (s *tencentProtocol) accept(data []byte) (sentence string, ready, final bool, err error) {
	if s.completed {
		return
	}
	var msg struct {
		Code    *int            `json:"code"`
		VoiceID string          `json:"voice_id"`
		Final   int             `json:"final"`
		Result  json.RawMessage `json:"result"`
	}
	invalid := errors.New("腾讯实时识别返回了无效数据")
	if json.Unmarshal(data, &msg) != nil || msg.Code == nil {
		err = invalid
		return
	}
	if msg.VoiceID != "" && msg.VoiceID != s.voiceID {
		return
	}
	if *msg.Code != 0 {
		err = fmt.Errorf("腾讯实时识别错误（%d）", *msg.Code)
		return
	}
	if msg.Final < 0 || msg.Final > 1 {
		err = invalid
		return
	}
	var result tencentResult
	raw := strings.TrimSpace(string(msg.Result))
	if raw != "" && raw != "null" && raw != "{}" {
		if json.Unmarshal(msg.Result, &result) != nil || result.SliceType == nil || result.Index == nil || *result.SliceType < 0 || *result.SliceType > 2 || *result.Index < 0 {
			err = invalid
			return
		}
		if *result.SliceType == 2 && !s.stable[*result.Index] {
			if s.stable == nil {
				s.stable = make(map[int]bool)
			}
			s.stable[*result.Index] = true
			sentence = result.Text
		}
	}
	ready = !s.ready
	s.ready = true
	final = msg.Final == 1
	s.completed = final
	return
}

// RunTencentRealtime owns one stream. nextPCM must honor cancellation and return io.EOF
// only after the key-release boundary, including the final partial PCM frame.
func RunTencentRealtime(ctx context.Context, p config.Provider, nextPCM func(context.Context) ([]byte, error), onSentence func(string) error) error {
	if err := ValidateTencentProvider(p); err != nil {
		return err
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return errors.New("无法准备实时识别连接")
	}
	nonce, err := rand.Int(rand.Reader, big.NewInt(2147483646))
	if err != nil {
		return errors.New("无法准备实时识别连接")
	}
	voiceID := hex.EncodeToString(id)
	params, err := tencentParameters(p, time.Now().Unix(), strconv.FormatInt(nonce.Int64()+1, 10), voiceID)
	if err != nil {
		return err
	}
	address, err := tencentSignedURL(p, params)
	if err != nil {
		return err
	}
	return runTencentSocket(ctx, address, voiceID, nextPCM, onSentence)
}

func runTencentSocket(parent context.Context, address, voiceID string, nextPCM func(context.Context) ([]byte, error), onSentence func(string) error) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	dialer := websocket.Dialer{HandshakeTimeout: 8 * time.Second, Proxy: nil}
	conn, response, err := dialer.DialContext(ctx, address, nil)
	if response != nil && response.Body != nil {
		response.Body.Close()
	}
	if err != nil {
		return errors.New("腾讯实时识别连接失败")
	}
	defer conn.Close()
	stopClose := context.AfterFunc(ctx, func() { conn.Close() })
	defer stopClose()
	conn.SetReadLimit(1 << 20)
	_ = conn.SetReadDeadline(time.Now().Add(8 * time.Second))
	ready := make(chan struct{})
	done := make(chan error, 1)
	var workers sync.WaitGroup
	workers.Add(1)
	defer func() { cancel(); conn.Close(); workers.Wait() }()
	go func() {
		defer workers.Done()
		state := tencentProtocol{voiceID: voiceID}
		for {
			kind, data, err := conn.ReadMessage()
			if err != nil {
				done <- errors.New("腾讯实时识别在完成前断开连接")
				return
			}
			if kind != websocket.TextMessage {
				done <- errors.New("腾讯实时识别返回了无效数据")
				return
			}
			text, first, final, err := state.accept(data)
			if err != nil {
				done <- err
				return
			}
			if first {
				_ = conn.SetReadDeadline(time.Now().Add(90 * time.Second))
				close(ready)
			}
			if text != "" && onSentence != nil {
				if err := onSentence(text); err != nil {
					done <- err
					return
				}
			}
			if final {
				done <- nil
				return
			}
		}
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-done:
		return err
	case <-ready:
	}
	// Reading audio and writing are independent of receiving results, so network failures
	// also interrupt a source waiting for microphone data.
	sent := make(chan error, 1)
	workers.Add(1)
	go func() {
		defer workers.Done()
		var total int
		for {
			pcm, err := nextPCM(ctx)
			if err == io.EOF {
				_ = conn.SetWriteDeadline(time.Now().Add(8 * time.Second))
				sent <- conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"end"}`))
				return
			}
			if err != nil {
				sent <- errors.New("实时识别录音读取失败")
				return
			}
			if len(pcm) == 0 || len(pcm)%2 != 0 || len(pcm) > TencentFrameBytes || total+len(pcm) > 60*16000*2 {
				sent <- errors.New("实时识别音频格式或长度无效")
				return
			}
			total += len(pcm)
			_ = conn.SetWriteDeadline(time.Now().Add(8 * time.Second))
			if conn.WriteMessage(websocket.BinaryMessage, pcm) != nil {
				sent <- errors.New("腾讯实时识别音频发送失败")
				return
			}
			timer := time.NewTimer(time.Duration(len(pcm)) * time.Second / (16000 * 2))
			select {
			case <-ctx.Done():
				timer.Stop()
				sent <- ctx.Err()
				return
			case <-timer.C:
			}
		}
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-done:
		return err
	case err := <-sent:
		if err != nil {
			return errors.New("腾讯实时识别音频发送失败")
		}
	}
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-done:
		if err == nil {
			_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
		}
		return err
	case <-timer.C:
		return errors.New("等待腾讯实时识别最终结果超时")
	}
}
