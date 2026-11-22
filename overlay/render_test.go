package overlay

import (
	"image/color"
	"math"
	"testing"
	"time"
)

func TestTimerText(t *testing.T) {
	for _, tc := range []struct {
		elapsed time.Duration
		want    string
	}{
		{0, "00:00"}, {8 * time.Second, "00:08"}, {59 * time.Second, "00:59"},
		{time.Minute, "01:00"}, {300 * time.Second, "05:00"}, {-time.Second, "00:00"},
	} {
		if got := timerText(tc.elapsed); got != tc.want {
			t.Errorf("timerText(%v) = %q, want %q", tc.elapsed, got, tc.want)
		}
	}
}

func TestMeterRespondsToRealVolume(t *testing.T) {
	var m meter
	m.push(0)
	if m.level != 0 {
		t.Fatal("silence should not animate")
	}
	m.push(0.5)
	if m.level <= 0 || m.bars[barCount-1] != m.level {
		t.Fatal("speech did not raise meter")
	}
	previous := m.level
	m.push(0)
	if m.level >= previous || m.level <= 0 {
		t.Fatal("meter should decay smoothly")
	}
	if m.bars[barCount-2] != previous {
		t.Fatal("waveform history missing")
	}
	for i := 0; i < 100; i++ {
		m.push(0)
	}
	if m.level > 0.001 {
		t.Fatal("meter failed to settle")
	}
}

func TestMeterRejectsInvalidValues(t *testing.T) {
	var m meter
	for _, v := range []float64{-1, math.NaN(), math.Inf(1), 2} {
		m.push(v)
		if math.IsNaN(m.level) || m.level < 0 || m.level > 1 {
			t.Fatalf("invalid meter: %v", m.level)
		}
	}
}

func TestRenderColorsAndTransparency(t *testing.T) {
	var bars [barCount]float64
	for i := range bars {
		bars[i] = 0.7
	}
	for _, scale := range []float64{1, 1.25, 1.5, 2} {
		img := render(scale, bars)
		if img.Rect.Dx() != int(math.Round(width*scale)) || img.Rect.Dy() != int(math.Round(height*scale)) {
			t.Fatal("incorrect DPI size")
		}
		if got := img.RGBAAt(0, 0); got.A != 0 {
			t.Errorf("corner not transparent: %v", got)
		}
		if got := img.RGBAAt(int(75*scale), int(37*scale)); got != background {
			t.Errorf("background = %v, want %v", got, background)
		}
		if got := img.RGBAAt(int(84*scale), int(37*scale)); got != teal {
			t.Errorf("bar color = %v, want %v", got, teal)
		}
		for y := 0; y < img.Rect.Dy(); y++ {
			for x := 0; x < img.Rect.Dx(); x++ {
				p := color.RGBAModel.Convert(img.At(x, y)).(color.RGBA)
				if p.R > p.A || p.G > p.A || p.B > p.A {
					t.Fatal("invalid premultiplied alpha")
				}
			}
		}
	}
}
