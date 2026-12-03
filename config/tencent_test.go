package config

import (
	"path/filepath"
	"testing"
)

func TestTencentProviderRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := store.Get()
	index := -1
	for i, p := range cfg.Providers {
		if p.Type == TencentRealtime {
			index = i
		}
	}
	if index < 0 {
		t.Fatal("missing realtime preset")
	}
	p := &cfg.Providers[index]
	if p.Model != "Hy-ASR-3.0-preview" || p.BaseURL != "wss://asr.cloud.tencent.com/asr/v2/" {
		t.Fatal("incorrect preset")
	}
	p.AppID = "1234567890"
	p.SecretID = "test-only-id"
	p.SecretKey = "test-only-secret"
	cfg.Active = p.Name
	if err := store.Set(cfg); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := reloaded.Get().ActiveProvider()
	if err != nil {
		t.Fatal(err)
	}
	if got != *p {
		t.Fatal("realtime configuration was not preserved")
	}
}
