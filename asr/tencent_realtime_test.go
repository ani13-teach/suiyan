package asr

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"suiyan/config"
)

func testTencentProvider() config.Provider {
	return config.Provider{Type: config.TencentRealtime, BaseURL: "wss://asr.cloud.tencent.com/asr/v2/", AppID: "1234567890", SecretID: "AKID_TEST_ONLY", SecretKey: "not-a-real-secret+/?", Model: "Hy-ASR-3.0-preview"}
}

func TestTencentSignature(t *testing.T) {
	p := testTencentProvider()
	params, err := tencentParameters(p, 1700000000, "12345678", "unit-test-voice")
	if err != nil {
		t.Fatal(err)
	}
	address, err := tencentSignedURL(p, params)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Query().Get("signature"); got != "M8T8dvUCJrXC6qrIGooysoi+1ng=" {
		t.Fatalf("signature = %q", got)
	}
	if len(params) != 7 || params["voice_format"] != "1" || params["engine_model_type"] != "Hy-ASR-3.0-preview" {
		t.Fatal("unexpected protocol parameters")
	}
	if strings.Contains(address, p.SecretKey) {
		t.Fatal("secret key in URL")
	}
}

func TestTencentCredentials(t *testing.T) {
	p := testTencentProvider()
	if err := ValidateTencentProvider(p); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*config.Provider){
		func(p *config.Provider) { p.AppID = "0" }, func(p *config.Provider) { p.SecretKey = "" },
		func(p *config.Provider) { p.SecretID = "bad id" }, func(p *config.Provider) { p.BaseURL = "https://example.com" },
	} {
		q := p
		mutate(&q)
		if ValidateTencentProvider(q) == nil {
			t.Fatal("invalid provider accepted")
		}
	}
	if _, err := NewClient().Transcribe(context.Background(), p, []byte{1}, "audio/wav", "auto"); err == nil {
		t.Fatal("realtime entered HTTP path")
	}
}

func TestTencentProtocol(t *testing.T) {
	s := tencentProtocol{voiceID: "voice"}
	for i, input := range []struct {
		raw, text    string
		first, final bool
	}{
		{`{"code":0,"voice_id":"other"}`, "", false, false},
		{`{"code":0}`, "", true, false},
		{`{"code":0,"result":{"index":0,"slice_type":1,"voice_text_str":"草稿"}}`, "", false, false},
		{`{"code":0,"result":{"index":0,"slice_type":2,"voice_text_str":"你好。"}}`, "你好。", false, false},
		{`{"code":0,"result":{"index":0,"slice_type":2,"voice_text_str":"重复。"}}`, "", false, false},
		{`{"code":0,"final":1,"result":{"index":1,"slice_type":2,"voice_text_str":"结束。"}}`, "结束。", false, true},
		{`{"code":0,"final":1}`, "", false, false},
	} {
		text, first, final, err := s.accept([]byte(input.raw))
		if err != nil || text != input.text || first != input.first || final != input.final {
			t.Fatalf("message %d: %q %v %v %v", i, text, first, final, err)
		}
	}
	for _, raw := range []string{`{}`, `{"code":"0"}`, `{"code":0,"final":2}`, `{"code":0,"result":{"index":-1,"slice_type":2}}`, `{"code":0,"result":[]}`} {
		s := tencentProtocol{}
		if _, _, _, err := s.accept([]byte(raw)); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	s = tencentProtocol{}
	_, _, _, err := s.accept([]byte(`{"code":4001,"message":"private signed URL and credentials"}`))
	if err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal("unsafe vendor error")
	}
}

func TestTencentLiveTransport(t *testing.T) {
	frames := make(chan []byte, 3)
	firstReceived := make(chan struct{})
	committed := make(chan string, 4)
	serverErr := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			serverErr <- err
			return
		}
		defer c.Close()
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		if err = c.WriteMessage(websocket.TextMessage, []byte(`{"code":0}`)); err != nil {
			serverErr <- err
			return
		}
		count := 0
		for {
			kind, data, err := c.ReadMessage()
			if err != nil {
				serverErr <- err
				return
			}
			if kind == websocket.TextMessage {
				if string(data) != `{"type":"end"}` || count != 2 {
					serverErr <- errors.New("wrong end or frame count")
					return
				}
				break
			}
			if kind != websocket.BinaryMessage || len(data) != TencentFrameBytes || data[0] != byte(count+1) {
				serverErr <- errors.New("incorrect PCM frame")
				return
			}
			count++
			if count == 1 {
				close(firstReceived)
				for _, msg := range []string{`{"code":0,"result":{"index":0,"slice_type":1,"voice_text_str":"草稿"}}`, `{"code":0,"result":{"index":0,"slice_type":2,"voice_text_str":"第一句。"}}`, `{"code":0,"result":{"index":0,"slice_type":2,"voice_text_str":"重复"}}`} {
					if err = c.WriteMessage(websocket.TextMessage, []byte(msg)); err != nil {
						serverErr <- err
						return
					}
				}
			}
		}
		serverErr <- c.WriteMessage(websocket.TextMessage, []byte(`{"code":0,"final":1,"result":{"index":1,"slice_type":2,"voice_text_str":"第二句。"}}`))
		_, _, _ = c.ReadMessage()
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runTencentSocket(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), "voice", func(ctx context.Context) ([]byte, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case frame, ok := <-frames:
				if !ok {
					return nil, io.EOF
				}
				return frame, nil
			}
		}, func(s string) error { committed <- s; return nil })
	}()
	frame := make([]byte, TencentFrameBytes)
	frame[0] = 1
	frames <- frame
	select {
	case <-firstReceived:
	case <-ctx.Done():
		t.Fatal("no live audio")
	}
	select {
	case text := <-committed:
		if text != "第一句。" {
			t.Fatal(text)
		}
	case <-ctx.Done():
		t.Fatal("sentence was not committed before release")
	}
	frame = make([]byte, TencentFrameBytes)
	frame[0] = 2
	frames <- frame
	close(frames)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-serverErr; err != nil {
		t.Fatal(err)
	}
	if text := <-committed; text != "第二句。" {
		t.Fatal(text)
	}
	if len(committed) != 0 {
		t.Fatal("duplicate sentence")
	}
}

func TestTencentDisconnectCancelsAudioWait(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.WriteMessage(websocket.TextMessage, []byte(`{"code":0}`))
		_ = c.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "private details"))
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := runTencentSocket(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), "voice", func(ctx context.Context) ([]byte, error) { <-ctx.Done(); return nil, ctx.Err() }, nil)
	if err == nil || strings.Contains(err.Error(), "private") || ctx.Err() != nil {
		t.Fatalf("disconnect handling: %v", err)
	}
}
