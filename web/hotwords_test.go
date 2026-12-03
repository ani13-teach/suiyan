package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"suiyan/config"
)

func TestHotwordSettingsAPI(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	store, err := config.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	callbacks := 0
	server := New(store, func(config.Config) error { callbacks++; return nil })
	cfg := store.Get()
	cfg.Providers = []config.Provider{{Name: "realtime", Type: config.TencentRealtime, Hotwords: "腾讯云,ASR|10"}}
	put := func() *httptest.ResponseRecorder {
		t.Helper()
		data, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		server.putConfig(response, httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewReader(data)))
		return response
	}
	if response := put(); response.Code != http.StatusOK || callbacks != 1 {
		t.Fatalf("save failed: %d, %s", response.Code, response.Body.String())
	}
	response := httptest.NewRecorder()
	server.getConfig(response, httptest.NewRequest(http.MethodGet, "/api/config", nil))
	var got config.Config
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Providers[0].Hotwords != "腾讯云|5\nASR|10" {
		t.Fatal("saved hotwords not returned")
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Providers[0].Hotwords = "private&needvad=1"
	response = put()
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "热词") || strings.Contains(response.Body.String(), "private") {
		t.Fatalf("invalid save response: %d, %s", response.Code, response.Body.String())
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) || callbacks != 1 {
		t.Fatal("invalid save changed config or triggered callback")
	}
	cfg.Providers[0].Hotwords = ""
	if response := put(); response.Code != http.StatusOK || store.Get().Providers[0].Hotwords != "" {
		t.Fatal("clear did not persist")
	}
}
