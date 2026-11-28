package web

import (
	"net/http/httptest"
	"strings"
	"testing"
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
	for _, want := range []string{"<title>随言 Suiyan 设置</title>", "<h1>随言 Suiyan 设置</h1>"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(body, "MiMo Voice") {
		t.Error("settings page contains the old product name")
	}
}
