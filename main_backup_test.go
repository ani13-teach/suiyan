//go:build windows

package main

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

func TestUniqueBackupPath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")

	p1 := uniqueBackupPath(path)
	if !regexp.MustCompile(`config\.json\.bak-\d{8}-\d{6}$`).MatchString(p1) {
		t.Fatalf("backup name missing timestamp: %q", p1)
	}
	if _, err := os.Stat(p1); !os.IsNotExist(err) {
		t.Fatalf("backup path should not exist yet: %q", p1)
	}

	// 同秒内连续调用不得返回同一路径（不覆盖旧备份）
	p2 := uniqueBackupPath(path)
	if p1 == p2 {
		t.Fatalf("backup paths collide: %q", p1)
	}

	// 已存在的备份名必须被跳过
	if err := os.WriteFile(p1, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p2, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	p3 := uniqueBackupPath(path)
	if p3 == p1 || p3 == p2 {
		t.Fatalf("existing backup would be overwritten: %q", p3)
	}
	if _, err := os.Stat(p3); !os.IsNotExist(err) {
		t.Fatalf("new backup path should be free: %q", p3)
	}
}
