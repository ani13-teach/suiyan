package asr

import (
	"context"
	"errors"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"suiyan/config"
)

func TestTencentHotwordsSignature(t *testing.T) {
	p := testTencentProvider()
	p.Hotwords = "腾讯云|10\nASR"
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
	if params["hotword_list"] != "腾讯云|10,ASR|5" || u.Query().Get("hotword_list") != params["hotword_list"] {
		t.Fatal("hotwords not transported intact")
	}
	if u.Query().Get("signature") != "fGRX0iOnOErqnosmz96eF7ce+uo=" {
		t.Fatal("Chinese hotwords were not signed as raw UTF-8")
	}
	if !strings.Contains(u.RawQuery, "hotword_list=%E8%85%BE%E8%AE%AF%E4%BA%91%7C10%2CASR%7C5") {
		t.Fatal("hotwords not percent-encoded for transport")
	}
	if strings.Contains(address, p.SecretKey) {
		t.Fatal("secret key in URL")
	}
}

func TestTencentBlankHotwordsPreserveRequest(t *testing.T) {
	p := testTencentProvider()
	original, err := tencentParameters(p, 1700000000, "12345678", "voice")
	if err != nil {
		t.Fatal(err)
	}
	p.Hotwords = "\n ， "
	got, err := tencentParameters(p, 1700000000, "12345678", "voice")
	if err != nil || !reflect.DeepEqual(got, original) {
		t.Fatalf("blank hotwords changed request: %v", err)
	}
	if _, ok := got["hotword_list"]; ok {
		t.Fatal("empty hotword_list was sent")
	}
}

func TestTencentInvalidHotwordsFailBeforeAudio(t *testing.T) {
	p := testTencentProvider()
	p.Hotwords = "private&needvad=1"
	if !errors.Is(ValidateTencentProvider(p), config.ErrInvalidHotwords) {
		t.Fatal("provider validation accepted invalid hotwords")
	}
	if params, err := tencentParameters(p, 1, "2", "voice"); params != nil || !errors.Is(err, config.ErrInvalidHotwords) {
		t.Fatal("invalid hotwords entered signing parameters")
	}
	err := RunTencentRealtime(context.Background(), p, func(context.Context) ([]byte, error) { t.Fatal("audio read before validation"); return nil, nil }, nil)
	if !errors.Is(err, config.ErrInvalidHotwords) || strings.Contains(err.Error(), p.Hotwords) {
		t.Fatalf("invalid runtime error: %v", err)
	}
}
