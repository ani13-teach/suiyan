package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
)

// ErrInvalidConfig 表示配置文件内容是无效 JSON（区别于普通 I/O 错误）。
// 调用方可据此决定是否备份重建；I/O 与迁移写回错误不得当作配置损坏处理。
var ErrInvalidConfig = errors.New("config: invalid JSON")

type ProviderType string

const (
	ChatCompletions     ProviderType = "chat_completions"
	AudioTranscriptions ProviderType = "audio_transcriptions"
	SyncTranscribe      ProviderType = "sync_transcribe"
	TencentRealtime     ProviderType = "tencent_realtime"
)

// 数值上限。MaxRecordSecLimit 为 60s：环形缓冲容量为 120s
// （recorder/resample.go RingCapacitySec），但录音区间快照要求
// 从 startMark 到停止时刻的数据完整保留，留出容量余量，避免丢头。
const (
	MaxRecordSecLimit  = 60
	MaxStartupDelaySec = 300
	MaxLogMB           = 100
	MaxLogFiles        = 20
)

type Provider struct {
	Name      string       `json:"name"`
	Type      ProviderType `json:"type"`
	BaseURL   string       `json:"base_url"`
	APIKey    string       `json:"api_key"`
	Model     string       `json:"model"`
	AppID     string       `json:"app_id,omitempty"`
	SecretID  string       `json:"secret_id,omitempty"`
	SecretKey string       `json:"secret_key,omitempty"`
	Hotwords  string       `json:"hotwords,omitempty"`
}

type Config struct {
	Hotkey           string     `json:"hotkey"`
	MaxRecordSec     int        `json:"max_record_sec"`
	Language         string     `json:"language"`
	Active           string     `json:"active_provider"`
	Providers        []Provider `json:"providers"`
	StartWithWindows bool       `json:"start_with_windows"`
	StartupDelaySec  int        `json:"startup_delay_sec"`
	LogMaxMB         int        `json:"log_max_mb"`
	LogMaxFiles      int        `json:"log_max_files"`
}

func Default() Config {
	return Config{
		Hotkey:           "right_alt",
		MaxRecordSec:     60,
		Language:         "auto",
		Active:           "mimo",
		StartWithWindows: false,
		StartupDelaySec:  5,
		LogMaxMB:         5,
		LogMaxFiles:      5,
		Providers: []Provider{
			{
				Name:    "mimo",
				Type:    ChatCompletions,
				BaseURL: "https://api.xiaomimimo.com/v1",
				Model:   "mimo-v2.5-asr",
			},
			{
				Name:    "hunyuan",
				Type:    SyncTranscribe,
				BaseURL: "https://tokenhub.tencentmaas.com/v1",
				Model:   "hy-asr-3.0-preview",
			},
			{
				Name:    "tencent_realtime",
				Type:    TencentRealtime,
				BaseURL: "wss://asr.cloud.tencent.com/asr/v2/",
				Model:   "Hy-ASR-3.0-preview",
			},
		},
	}
}

// Normalize 修正非法值：MaxRecordSec clamp 到缓冲能力以内，其余 clamp 到合理范围。
func (c *Config) Normalize() {
	if c.MaxRecordSec < 1 {
		c.MaxRecordSec = 60
	}
	if c.MaxRecordSec > MaxRecordSecLimit {
		c.MaxRecordSec = MaxRecordSecLimit
	}
	if c.Language == "" {
		c.Language = "auto"
	}
	if c.Hotkey == "" {
		c.Hotkey = "right_alt"
	}
	if c.StartupDelaySec < 0 {
		c.StartupDelaySec = 0
	}
	if c.StartupDelaySec > MaxStartupDelaySec {
		c.StartupDelaySec = MaxStartupDelaySec
	}
	if c.LogMaxMB < 1 {
		c.LogMaxMB = 5
	}
	if c.LogMaxMB > MaxLogMB {
		c.LogMaxMB = MaxLogMB
	}
	if c.LogMaxFiles < 1 {
		c.LogMaxFiles = 5
	}
	if c.LogMaxFiles > MaxLogFiles {
		c.LogMaxFiles = MaxLogFiles
	}
}

func (c Config) ActiveProvider() (Provider, error) {
	for _, p := range c.Providers {
		if p.Name == c.Active {
			return p, nil
		}
	}
	return Provider{}, errors.New("active provider not found")
}

type Store struct {
	path string
	mu   sync.RWMutex
	cfg  Config
}

func Open(path string) (*Store, error) {
	s := &Store{path: path}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		s.cfg = Default()
		return s, s.Save()
	} else if err != nil {
		return nil, err
	}
	if err := s.Reload(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) Get() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return clone(s.cfg)
}

func (s *Store) Set(c Config) error {
	c = clone(c)
	for i := range c.Providers {
		p := &c.Providers[i]
		if p.Type != TencentRealtime {
			continue
		}
		list, err := TencentHotwordList(p.Hotwords)
		if err != nil {
			return err
		}
		p.Hotwords = strings.ReplaceAll(list, ",", "\n")
	}
	c.Normalize()
	// 事务式：整个“写盘 → 提交内存”过程持写锁串行化。
	// 并发 PUT 不会交错（前一个 PUT 的写入/提交不会被后一个插入中间态），
	// 且只有写盘成功后才提交内存——保存失败时内存保持不变。
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.writeFile(c); err != nil {
		return err
	}
	s.cfg = clone(c)
	return nil
}

func (s *Store) Reload() error {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return err // 普通 I/O 错误，与 JSON 无效区分
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidConfig, err)
	}
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return fmt.Errorf("%w: config is null", ErrInvalidConfig)
	}
	// 旧配置缺少新字段时补默认值（按字段是否存在判断，显式写入的合法值不改动）。
	before := clone(c)
	fillMissingFields(data, &c)
	// 若补齐/规范化后与原始值不一致，则持久化迁移
	// （仅写回本配置文件，不输出、不外发任何字段）。
	c.Normalize()
	if !reflect.DeepEqual(before, c) {
		// 迁移写回失败视为 I/O 类错误：返回错误且不改变内存。
		s.mu.Lock()
		err := s.writeFile(c)
		s.mu.Unlock()
		if err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.cfg = clone(c)
	s.mu.Unlock()
	return nil
}

// fillMissingFields 用 Default() 的值补齐 JSON 中缺失的字段，
// 使旧版本配置在加载后立即获得新字段的默认值（随后由 Reload 持久化）。
func fillMissingFields(data []byte, c *Config) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return
	}
	d := Default()
	if _, ok := m["hotkey"]; !ok {
		c.Hotkey = d.Hotkey
	}
	if _, ok := m["max_record_sec"]; !ok {
		c.MaxRecordSec = d.MaxRecordSec
	}
	if _, ok := m["language"]; !ok {
		c.Language = d.Language
	}
	if _, ok := m["active_provider"]; !ok {
		c.Active = d.Active
	}
	if _, ok := m["providers"]; !ok {
		c.Providers = append([]Provider(nil), d.Providers...)
	}
	if _, ok := m["start_with_windows"]; !ok {
		c.StartWithWindows = d.StartWithWindows
	}
	if _, ok := m["startup_delay_sec"]; !ok {
		c.StartupDelaySec = d.StartupDelaySec
	}
	if _, ok := m["log_max_mb"]; !ok {
		c.LogMaxMB = d.LogMaxMB
	}
	if _, ok := m["log_max_files"]; !ok {
		c.LogMaxFiles = d.LogMaxFiles
	}
}

func (s *Store) Save() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeFile(s.cfg)
}

// writeFile 把 cfg 序列化后以“唯一临时文件 + rename”原子写入 s.path：
// 写盘（含 rename）成功后才由调用方提交内存。
// 调用方必须持有 s.mu 写锁；失败时清理临时文件并返回错误。
func (s *Store) writeFile(c Config) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0755); err != nil {
		return err
	}
	// 每次使用唯一临时文件名，并发/残留的 .tmp 互不覆盖。
	tmp, err := os.CreateTemp(filepath.Dir(s.path), filepath.Base(s.path)+".tmp-")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := renameFile(tmpName, s.path); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

// renameFile 为 os.Rename 的间接层，测试可替换以模拟写盘失败。
var renameFile = os.Rename

// DefaultStore 返回仅含内存默认配置的 Store（不读盘、不写盘），
// 供配置 I/O/迁移错误降级使用；后续 Set 仍会尝试写盘。
func DefaultStore(path string) *Store {
	s := &Store{path: path}
	s.cfg = Default()
	return s
}

func clone(c Config) Config {
	c.Providers = append([]Provider(nil), c.Providers...)
	return c
}
