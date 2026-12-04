package web

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"suiyan/brand"
	"suiyan/config"
)

func TestSettingsPageBranding(t *testing.T) {
	response := httptest.NewRecorder()
	(&Server{}).index(response, httptest.NewRequest("GET", "/", nil))
	if response.Code != 200 {
		t.Fatalf("status = %d", response.Code)
	}
	if got := response.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Fatalf("content type = %q", got)
	}
	body := response.Body.String()
	for _, want := range []string{"<title>随言 Suiyan 设置</title>", "<h1>随言 Suiyan 设置</h1>", `src="/icon.png"`, `href="/favicon.ico"`, "--accent: #2563eb;"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(body, "MiMo Voice") {
		t.Error("settings page contains the old product name")
	}
}

func TestSettingsPageWithoutActiveProviderSelector(t *testing.T) {
	body := string(indexHTML)
	for _, removed := range []string{"当前供应商", `id="active"`, `$('active')`} {
		if strings.Contains(body, removed) {
			t.Errorf("settings page still contains %q", removed)
		}
	}
	for _, want := range []string{`id="name"`, `id="add"`, `id="delete"`, `cfg.active_provider = cfg.providers[currentIndex()].name`} {
		if !strings.Contains(body, want) {
			t.Errorf("settings page missing provider configuration %q", want)
		}
	}
}

func TestBrandAssetRoutes(t *testing.T) {
	server := New(config.DefaultStore(""), nil)
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close(context.Background()) })
	for _, tc := range []struct {
		path string
		kind string
		body []byte
	}{
		{"/icon.png", "image/png", brand.PNG},
		{"/favicon.ico", "image/x-icon", brand.ICO},
	} {
		t.Run(tc.path, func(t *testing.T) {
			response, err := http.Get(server.URL() + tc.path)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != tc.kind {
				t.Fatalf("response: status %d, type %q", response.StatusCode, response.Header.Get("Content-Type"))
			}
			if !bytes.Equal(body, tc.body) {
				t.Error("asset response differs from embedded brand asset")
			}
		})
	}
	response, err := http.Get(server.URL() + "/missing.png")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown asset status = %d", response.StatusCode)
	}
}
