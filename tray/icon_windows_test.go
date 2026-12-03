//go:build windows

package tray

import "testing"

func TestLoadBrandIcon(t *testing.T) {
	icon, err := loadBrandIcon()
	if err != nil {
		t.Fatal(err)
	}
	if icon == 0 {
		t.Fatal("brand icon handle is null")
	}
	if ok, _, err := destroyIcon.Call(icon); ok == 0 {
		t.Fatalf("DestroyIcon: %v", err)
	}
}
