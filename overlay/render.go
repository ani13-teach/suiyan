package overlay

import (
	"image"
	"image/color"
	"math"
	"time"
)

const (
	width    = 400
	height   = 80
	barCount = 25
)

var (
	background = color.RGBA{R: 39, G: 44, B: 50, A: 255}
	border     = color.RGBA{R: 81, G: 87, B: 94, A: 255}
	microphone = color.RGBA{R: 242, G: 245, B: 248, A: 255}
	teal       = color.RGBA{R: 23, G: 216, B: 209, A: 255}
)

type meter struct {
	bars  [barCount]float64
	level float64
}

func (m *meter) push(rms float64) {
	level := 0.0
	if rms > 0 && !math.IsNaN(rms) && !math.IsInf(rms, 0) {
		level = math.Max(0, math.Min(1, (20*math.Log10(rms)+54)/48))
	}
	// 音量上升快、下降慢，保留说话停顿而不让音量条闪烁。
	factor := 0.3
	if level > m.level {
		factor = 0.75
	}
	m.level += (level - m.level) * factor
	copy(m.bars[:], m.bars[1:])
	m.bars[barCount-1] = m.level
}

func timerText(elapsed time.Duration) string {
	seconds := max(0, int(elapsed/time.Second))
	return fmtTimer(seconds/60%100, seconds%60)
}

func fmtTimer(minutes, seconds int) string {
	return string([]byte{'0' + byte(minutes/10), '0' + byte(minutes%10), ':', '0' + byte(seconds/10), '0' + byte(seconds%10)})
}

// render 绘制预乘 Alpha 图像，供 Windows 透明窗口直接使用。
func render(scale float64, bars [barCount]float64) *image.RGBA {
	w, h := int(math.Round(width*scale)), int(math.Round(height*scale))
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	c := canvas{img: img, scale: scale}
	c.shape(2, 8, 398, 79, color.RGBA{A: 255}, func(x, y float64) float64 {
		d := roundedDistance(x, y, 8, 12, 392, 70, 29)
		if d <= 0 {
			return 0.16
		}
		return 0.16 * math.Exp(-d*d/25)
	})
	c.roundRect(8, 8, 392, 66, 29, border)
	c.roundRect(9, 9, 391, 65, 28, background)

	// 话筒由胶囊、下方托架及支杆组成。
	c.roundRect(31, 20, 45, 43, 7, microphone)
	c.roundRect(33, 22, 43, 41, 5, background)
	c.shape(24, 31, 52, 51, microphone, func(x, y float64) float64 {
		if y < 37 {
			return coverage(math.Abs(math.Abs(x-38)-12) - 1.2)
		}
		return coverage(math.Abs(math.Hypot(x-38, y-37)-12) - 1.2)
	})
	c.roundRect(36.8, 49, 39.2, 55, 1.2, microphone)
	c.roundRect(31, 54, 45, 56.4, 1.2, microphone)
	c.roundRect(65, 21, 66, 53, 0.5, color.RGBA{R: 111, G: 118, B: 127, A: 255})

	for i, level := range bars {
		h := 4 + 23*math.Max(0, math.Min(1, level))
		x := 82 + float64(i)*8.4
		c.roundRect(x, 37-h/2, x+4.5, 37+h/2, 2.25, teal)
	}
	return img
}

type canvas struct {
	img   *image.RGBA
	scale float64
}

func roundedDistance(x, y, left, top, right, bottom, radius float64) float64 {
	qx := math.Abs(x-(left+right)/2) - ((right-left)/2 - radius)
	qy := math.Abs(y-(top+bottom)/2) - ((bottom-top)/2 - radius)
	return math.Hypot(math.Max(qx, 0), math.Max(qy, 0)) + math.Min(math.Max(qx, qy), 0) - radius
}

func coverage(distance float64) float64 {
	return math.Max(0, math.Min(1, 0.5-distance))
}

func (c canvas) roundRect(left, top, right, bottom, radius float64, col color.RGBA) {
	c.shape(left-1, top-1, right+1, bottom+1, col, func(x, y float64) float64 {
		return coverage(roundedDistance(x, y, left, top, right, bottom, radius) * c.scale)
	})
}

func (c canvas) shape(left, top, right, bottom float64, col color.RGBA, mask func(float64, float64) float64) {
	bounds := image.Rect(int(math.Floor(left*c.scale)), int(math.Floor(top*c.scale)), int(math.Ceil(right*c.scale)), int(math.Ceil(bottom*c.scale))).Intersect(c.img.Bounds())
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			a := mask((float64(x)+0.5)/c.scale, (float64(y)+0.5)/c.scale) * float64(col.A) / 255
			if a <= 0 {
				continue
			}
			i := c.img.PixOffset(x, y)
			p := c.img.Pix[i : i+4]
			p[0] = byte(float64(col.R)*a + float64(p[0])*(1-a))
			p[1] = byte(float64(col.G)*a + float64(p[1])*(1-a))
			p[2] = byte(float64(col.B)*a + float64(p[2])*(1-a))
			p[3] = byte(255*a + float64(p[3])*(1-a))
		}
	}
}
