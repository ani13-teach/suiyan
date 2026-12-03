package brand

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"testing"
)

func TestBrandPNG(t *testing.T) {
	im, err := png.Decode(bytes.NewReader(PNG))
	if err != nil {
		t.Fatal(err)
	}
	if im.Bounds().Dx() != 512 || im.Bounds().Dy() != 512 {
		t.Fatalf("brand image bounds = %v", im.Bounds())
	}
	for _, p := range [][2]int{{0, 0}, {256, 256}, {511, 511}} {
		if _, _, _, a := im.At(p[0], p[1]).RGBA(); a != 0 {
			t.Errorf("background at %v is not transparent", p)
		}
	}
	visible := 0
	for y := 0; y < 512; y++ {
		for x := 0; x < 512; x++ {
			r, g, b, a := im.At(x, y).RGBA()
			if a > 0 {
				visible++
				if a > 0x1000 && !(b > g && g > r) {
					t.Fatalf("non-blue foreground at %d,%d", x, y)
				}
			}
		}
	}
	if visible < 40000 {
		t.Fatalf("too few visible logo pixels: %d", visible)
	}
}

func TestIconImageSizes(t *testing.T) {
	for _, size := range []int{16, 20, 24, 32, 40, 48, 64, 128, 256} {
		data, err := IconImage(size)
		if err != nil {
			t.Fatal(err)
		}
		if len(data) < 40 || binary.LittleEndian.Uint32(data[:4]) != 40 {
			t.Fatalf("size %d: missing DIB frame", size)
		}
		if width := int(binary.LittleEndian.Uint32(data[4:8])); width != size {
			t.Errorf("size %d: frame width = %d", size, width)
		}
	}
	for size, want := range map[int]int{18: 20, 28: 32, 36: 40, 72: 128, 512: 256} {
		data, err := IconImage(size)
		if err != nil {
			t.Fatal(err)
		}
		if width := int(binary.LittleEndian.Uint32(data[4:8])); width != want {
			t.Errorf("size %d: frame width = %d, want %d", size, width, want)
		}
	}
}
