package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestTencentHotwordList(t *testing.T) {
	for _, tt := range []struct{ name, input, want string }{
		{"plain and weighted", " 腾讯云\r\nASR|11，光模块|10,800G\n\n", "腾讯云|5,ASR|11,光模块|10,800G|5"},
		{"last weight first position", "腾讯云\nASR\n腾讯云|10", "腾讯云|10,ASR|5"},
		{"blank", " \r\n,， ", ""},
		{"weight bounds", "词|1\n字|11", "词|1,字|11"},
		{"trim parts", " 腾讯云 | 10 ", "腾讯云|10"},
		{"character bounds", strings.Repeat("一", 10) + "," + strings.Repeat("a", 30), strings.Repeat("一", 10) + "|5," + strings.Repeat("a", 30) + "|5"},
		{"supplementary Han", strings.Repeat("𠀀", 10), strings.Repeat("𠀀", 10) + "|5"},
		{"mixed character bounds", strings.Repeat("一", 10) + strings.Repeat("a", 20), strings.Repeat("一", 10) + strings.Repeat("a", 20) + "|5"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := TencentHotwordList(tt.input)
			if err != nil || got != tt.want {
				t.Fatalf("got %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestTencentHotwordListRejectsInvalidInput(t *testing.T) {
	for _, input := range []string{
		strings.Repeat("一", 11), strings.Repeat("a", 31), strings.Repeat("𠀀", 11),
		"ASR 腾讯云", "foo\tbar", "foo\x00bar", "词&needvad=1", "foo-bar", "foo🙂", "|5",
		"词|0", "词|12", "词|100", "词|", "词|1.5", "词|abc", "词|5|6", "词|99999999999999999999999", string([]byte{0xff}),
	} {
		t.Run(fmt.Sprintf("%q", input), func(t *testing.T) {
			got, err := TencentHotwordList(input)
			if !errors.Is(err, ErrInvalidHotwords) || got != "" {
				t.Fatalf("invalid input accepted: %q, %v", got, err)
			}
			if strings.Contains(err.Error(), input) {
				t.Fatal("error contains private input")
			}
		})
	}
}

func TestTencentHotwordCount(t *testing.T) {
	words := make([]string, MaxTencentHotwords)
	for i := range words {
		words[i] = fmt.Sprintf("word%d", i)
	}
	input := strings.Join(words, "\n")
	got, err := TencentHotwordList(input + "\nword0|10")
	if err != nil || len(strings.Split(got, ",")) != 100 || !strings.HasPrefix(got, "word0|10,") {
		t.Fatalf("100-word boundary: %v", err)
	}
	if _, err := TencentHotwordList(input + "\nword100"); !errors.Is(err, ErrInvalidHotwords) {
		t.Fatalf("101 words accepted: %v", err)
	}
}

func TestTencentHotwordsStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := store.Get()
	cfg.Providers = []Provider{
		{Name: "realtime", Type: TencentRealtime, Hotwords: " 腾讯云，ASR\n腾讯云|10"},
		{Name: "second", Type: TencentRealtime, Hotwords: "光模块|8"},
		{Name: "other", Type: ChatCompletions, Hotwords: "untouched|100"},
	}
	original := clone(cfg)
	if err := store.Set(cfg); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg, original) {
		t.Fatal("Set modified caller configuration")
	}
	reloaded, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got := reloaded.Get()
	if got.Providers[0].Hotwords != "腾讯云|10\nASR|5" || got.Providers[1].Hotwords != "光模块|8" || got.Providers[2].Hotwords != "untouched|100" {
		t.Fatalf("hotwords changed: %#v", got.Providers)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	invalid := store.Get()
	invalid.Providers[0].Hotwords = "newWord"
	invalid.Providers[1].Hotwords = "bad&private=1"
	if err := store.Set(invalid); !errors.Is(err, ErrInvalidHotwords) {
		t.Fatalf("invalid save: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) || !reflect.DeepEqual(store.Get(), got) {
		t.Fatal("invalid hotwords changed disk or memory")
	}
	if invalid.Providers[0].Hotwords != "newWord" {
		t.Fatal("failed save changed caller configuration")
	}
	cfg = store.Get()
	cfg.Providers[0].Hotwords = " \n， "
	if err := store.Set(cfg); err != nil {
		t.Fatal(err)
	}
	if store.Get().Providers[0].Hotwords != "" {
		t.Fatal("clearing did not disable hotwords")
	}
}
