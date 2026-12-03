package web

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"time"

	"suiyan/brand"
	"suiyan/config"
)

//go:embed index.html
var indexHTML []byte

// OnSave 在配置保存成功后回调（如同步开机启动注册表项）。
type OnSave func(cfg config.Config) error

type Server struct {
	store  *config.Store
	onSave OnSave
	http   *http.Server
	url    string
}

func New(store *config.Store, onSave OnSave) *Server {
	return &Server{store: store, onSave: onSave}
}

func (s *Server) Start() error {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	s.url = "http://" + listener.Addr().String()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.index)
	mux.HandleFunc("GET /icon.png", s.icon)
	mux.HandleFunc("GET /favicon.ico", s.favicon)
	mux.HandleFunc("GET /api/config", s.getConfig)
	mux.HandleFunc("PUT /api/config", s.putConfig)
	s.http = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = s.http.Serve(listener) }()
	return nil
}

// URL 返回设置页地址。
func (s *Server) URL() string { return s.url }

func (s *Server) Open() error {
	if s.url == "" {
		return fmt.Errorf("settings server is not started")
	}
	switch runtime.GOOS {
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", s.url).Start()
	default:
		return exec.Command("xdg-open", s.url).Start()
	}
}

func (s *Server) Close(ctx context.Context) error {
	if s.http == nil {
		return nil
	}
	return s.http.Shutdown(ctx)
}

func (s *Server) index(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(indexHTML)
}

func (s *Server) icon(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(brand.PNG)
}

func (s *Server) favicon(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "image/x-icon")
	_, _ = w.Write(brand.ICO)
}

func (s *Server) getConfig(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.store.Get())
}

func (s *Server) putConfig(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	var cfg config.Config
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if err := dec.Decode(&cfg); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.store.Set(cfg); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, config.ErrInvalidHotwords) {
			status = http.StatusBadRequest
		}
		http.Error(w, err.Error(), status)
		return
	}
	if s.onSave != nil {
		if err := s.onSave(s.store.Get()); err != nil {
			// 配置已保存，但同步注册表失败时如实告知
			http.Error(w, "配置已保存，但开机启动更新失败："+err.Error(), http.StatusInternalServerError)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true}`))
}
