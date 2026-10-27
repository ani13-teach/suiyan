package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
)

func TestDefaults(t *testing.T) {
	c := Default()
	if c.MaxRecordSec != 60 {
		t.Errorf("MaxRecordSec = %d", c.MaxRecordSec)
	}
	if c.StartupDelaySec < 0 || c.StartupDelaySec > MaxStartupDelaySec {
		t.Errorf("StartupDelaySec = %d out of range", c.StartupDelaySec)
	}
	if c.LogMaxMB != 5 || c.LogMaxFiles != 5 {
		t.Errorf("log defaults = %d/%d", c.LogMaxMB, c.LogMaxFiles)
	}
}

func TestNormalizeClamps(t *testing.T) {
	c := Config{
		MaxRecordSec:    9999,
		StartupDelaySec: -5,
		LogMaxMB:        999,
		LogMaxFiles:     999,
	}
	c.Normalize()
	if c.MaxRecordSec != MaxRecordSecLimit {
		t.Errorf("MaxRecordSec = %d, want %d", c.MaxRecordSec, MaxRecordSecLimit)
	}
	if c.StartupDelaySec != 0 {
		t.Errorf("StartupDelaySec = %d, want 0", c.StartupDelaySec)
	}
	if c.LogMaxMB != MaxLogMB || c.LogMaxFiles != MaxLogFiles {
		t.Errorf("log = %d/%d, want %d/%d", c.LogMaxMB, c.LogMaxFiles, MaxLogMB, MaxLogFiles)
	}
	// 0 值回退默认
	c2 := Config{}
	c2.Normalize()
	if c2.MaxRecordSec != 60 || c2.LogMaxMB != 5 || c2.LogMaxFiles != 5 || c2.Language != "auto" {
		t.Errorf("zero-value fallback failed: %+v", c2)
	}
	// 合法值不变
	c3 := Config{MaxRecordSec: 30, StartupDelaySec: 10, LogMaxMB: 3, LogMaxFiles: 4}
	c3.Normalize()
	if c3.MaxRecordSec != 30 || c3.StartupDelaySec != 10 || c3.LogMaxMB != 3 || c3.LogMaxFiles != 4 {
		t.Errorf("valid values changed: %+v", c3)
	}
}

func TestStoreRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := s.Get()
	cfg.MaxRecordSec = 45
	cfg.StartWithWindows = true
	cfg.StartupDelaySec = 12
	if err := s.Set(cfg); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got := s2.Get()
	if got.MaxRecordSec != 45 || !got.StartWithWindows || got.StartupDelaySec != 12 {
		t.Errorf("round trip = %+v", got)
	}
}

func TestStoreMigratesMissingFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	raw := map[string]any{
		"hotkey":          "right_alt",
		"max_record_sec":  30,
		"language":        "auto",
		"active_provider": "mimo",
		"providers": []any{
			map[string]any{
				"name": "mimo", "type": "chat_completions",
				"base_url": "https://example.com/v1", "api_key": "sk-must-survive", "model": "m",
			},
		},
		// 缺少 start_with_windows / startup_delay_sec / log_max_mb / log_max_files
	}
	data, _ := json.Marshal(raw)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got := s.Get()
	if got.StartupDelaySec != 5 || got.LogMaxMB != 5 || got.LogMaxFiles != 5 {
		t.Errorf("missing fields not defaulted: %+v", got)
	}
	// 迁移必须已持久化到磁盘
	disk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var diskCfg Config
	if err := json.Unmarshal(disk, &diskCfg); err != nil {
		t.Fatalf("migrated file unreadable: %v", err)
	}
	if diskCfg.StartupDelaySec != 5 || diskCfg.LogMaxMB != 5 || diskCfg.LogMaxFiles != 5 {
		t.Errorf("migration not persisted: %+v", diskCfg)
	}
	// API key 必须保留在迁移后的配置中（迁移不得丢弃或外发密钥）
	if len(diskCfg.Providers) != 1 || diskCfg.Providers[0].APIKey != "sk-must-survive" {
		t.Errorf("api key lost during migration: %+v", diskCfg.Providers)
	}
}

func TestStoreNoRewriteWhenValid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	c := Default()
	c.MaxRecordSec = 30
	c.StartupDelaySec = 3
	c.LogMaxMB = 2
	c.LogMaxFiles = 4
	data, _ := json.MarshalIndent(c, "", "  ")
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	if _, err := Open(path); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Error("fully valid config was rewritten unnecessarily")
	}
}

func TestMaxRecordSecLimitWithinRing(t *testing.T) {
	// 录音上限必须落在环形缓冲实际容量之内（60s 限制，缓冲 120s，留出余量）
	if MaxRecordSecLimit > 60 {
		t.Errorf("MaxRecordSecLimit = %d, want <= 60", MaxRecordSecLimit)
	}
}

func TestStoreClampsOnReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	raw := map[string]any{
		"hotkey":            "right_alt",
		"max_record_sec":    5000,
		"language":          "auto",
		"active_provider":   "mimo",
		"providers":         []any{},
		"startup_delay_sec": 9999,
	}
	data, _ := json.Marshal(raw)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got := s.Get()
	if got.MaxRecordSec != MaxRecordSecLimit {
		t.Errorf("MaxRecordSec = %d, want %d", got.MaxRecordSec, MaxRecordSecLimit)
	}
	if got.StartupDelaySec != MaxStartupDelaySec {
		t.Errorf("StartupDelaySec = %d, want %d", got.StartupDelaySec, MaxStartupDelaySec)
	}
}

// Set 保存失败（rename 失败）时：内存不变、无残留临时文件，恢复后可重试成功。
func TestSetRollbackOnSaveFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	before := s.Get()

	// 把目标路径替换为目录，使 rename 必然失败（模拟写盘故障）
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0755); err != nil {
		t.Fatal(err)
	}

	c := before
	c.MaxRecordSec = 30
	if err := s.Set(c); err == nil {
		t.Fatal("Set should fail when rename fails")
	}
	// 保存失败不得改变内存
	got := s.Get()
	if !reflect.DeepEqual(got, before) {
		t.Fatalf("memory changed despite failed save: %+v", got)
	}
	// 失败后不得残留临时文件
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "config.json" {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("leftover files after failed save: %v", names)
	}
	// 故障恢复后 Set 应能成功并持久化
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := s.Set(c); err != nil {
		t.Fatalf("Set after recovery: %v", err)
	}
	disk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var dc Config
	if err := json.Unmarshal(disk, &dc); err != nil {
		t.Fatal(err)
	}
	if dc.MaxRecordSec != 30 {
		t.Fatalf("disk config after recovery = %+v", dc)
	}
}

// 并发 PUT：事务串行化保证最终内存与磁盘一致，且值来自最后一次成功的 Set。
func TestSetConcurrentConsistent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	const n = 16
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c := s.Get()
			c.MaxRecordSec = i + 1
			if err := s.Set(c); err != nil {
				t.Errorf("Set(%d): %v", i, err)
			}
		}(i)
	}
	wg.Wait()
	mem := s.Get()
	diskData, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var diskCfg Config
	if err := json.Unmarshal(diskData, &diskCfg); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(mem, diskCfg) {
		t.Fatalf("memory %+v != disk %+v", mem, diskCfg)
	}
	if mem.MaxRecordSec < 1 || mem.MaxRecordSec > n {
		t.Fatalf("MaxRecordSec = %d out of range", mem.MaxRecordSec)
	}
	// 磁盘上不得残留临时文件
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "config.json" {
			t.Fatalf("leftover file after concurrent saves: %v", e.Name())
		}
	}
}

// 无效 JSON 与普通 I/O 错误必须可区分（errors.Is(ErrInvalidConfig)）。
func TestReloadInvalidJSONDistinctFromIO(t *testing.T) {
	dir := t.TempDir()

	// 语法无效 → ErrInvalidConfig
	badPath := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badPath, []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := (&Store{path: badPath}).Reload(); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("invalid JSON err = %v, want ErrInvalidConfig", err)
	}

	// null 根值同样视为无效配置
	nullPath := filepath.Join(dir, "null.json")
	if err := os.WriteFile(nullPath, []byte("null"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := (&Store{path: nullPath}).Reload(); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("null config err = %v, want ErrInvalidConfig", err)
	}

	// 非对象根（数组）也是无效配置
	arrPath := filepath.Join(dir, "arr.json")
	if err := os.WriteFile(arrPath, []byte(`[1,2,3]`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := (&Store{path: arrPath}).Reload(); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("array root err = %v, want ErrInvalidConfig", err)
	}

	// 文件不存在 → 普通 I/O 错误，不得误报为无效 JSON
	if err := (&Store{path: filepath.Join(dir, "missing.json")}).Reload(); err == nil || errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("I/O error misclassified: %v", err)
	}
}

// 迁移写回失败：返回 I/O 类错误、内存不变、磁盘文件不被改写，恢复后可成功。
func TestReloadMigrationFailureKeepsMemory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	// 缺少新字段 → Reload 需要迁移写回
	raw := map[string]any{
		"hotkey":          "right_alt",
		"max_record_sec":  30,
		"language":        "auto",
		"active_provider": "mimo",
		"providers":       []any{},
	}
	data, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	s := &Store{path: path}
	s.cfg = Default()

	orig := renameFile
	renameFile = func(a, b string) error { return errors.New("simulated disk error") }
	defer func() { renameFile = orig }()

	if err := s.Reload(); err == nil {
		t.Fatal("migration write failure must return error")
	} else if errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("migration I/O error misclassified as invalid JSON: %v", err)
	}
	// 迁移写回失败 → 内存不变
	if !reflect.DeepEqual(s.Get(), Default()) {
		t.Fatalf("memory changed despite migration failure: %+v", s.Get())
	}
	// 磁盘文件未被改写
	disk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(disk, data) {
		t.Fatal("disk config modified despite migration failure")
	}
	// 恢复后再次 Reload 应成功迁移
	renameFile = orig
	if err := s.Reload(); err != nil {
		t.Fatalf("Reload after recovery: %v", err)
	}
	if s.Get().StartupDelaySec != 5 || s.Get().LogMaxMB != 5 {
		t.Fatalf("migration after recovery failed: %+v", s.Get())
	}
}
