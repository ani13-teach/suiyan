//go:build windows

package autostart

import (
	"errors"
	"reflect"
	"testing"
)

func TestUpdateValuesMigratesAfterWrite(t *testing.T) {
	var events []string
	command := `"C:\Apps\Suiyan\suiyan.exe" --autostart`
	err := updateValues(command, true, func(value string) error {
		events = append(events, "write:"+value)
		return nil
	}, func(name string) error {
		events = append(events, "remove:"+name)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"write:" + command, "remove:" + legacyValueName}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("events = %v, want %v", events, want)
	}
	if valueName != "Suiyan" {
		t.Fatalf("startup entry = %q", valueName)
	}
}

func TestUpdateValuesKeepsLegacyWhenWriteFails(t *testing.T) {
	wantErr := errors.New("write failed")
	removed := false
	err := updateValues("command", true, func(string) error {
		return wantErr
	}, func(string) error {
		removed = true
		return nil
	})
	if !errors.Is(err, wantErr) || removed {
		t.Fatalf("err = %v, removed = %v", err, removed)
	}
}

func TestUpdateValuesDisablesBothNames(t *testing.T) {
	var removed []string
	err := updateValues("", false, func(string) error {
		t.Fatal("disabled startup must not write an entry")
		return nil
	}, func(name string) error {
		removed = append(removed, name)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{valueName, legacyValueName}; !reflect.DeepEqual(removed, want) {
		t.Fatalf("removed = %v, want %v", removed, want)
	}
}

func TestUpdateValuesReportsRemovalFailure(t *testing.T) {
	wantErr := errors.New("remove failed")
	for _, enabled := range []bool{true, false} {
		err := updateValues("command", enabled, func(string) error { return nil }, func(string) error { return wantErr })
		if !errors.Is(err, wantErr) {
			t.Fatalf("enabled = %v, err = %v", enabled, err)
		}
	}
}
