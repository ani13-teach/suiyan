package brand

import (
	_ "embed"
	"encoding/binary"
	"fmt"
)

//go:embed icon.png
var PNG []byte

//go:embed icon.ico
var ICO []byte

// IconImage returns the closest ICO image, preferring a larger frame over upscaling.
func IconImage(size int) ([]byte, error) {
	if len(ICO) < 6 || binary.LittleEndian.Uint16(ICO[:2]) != 0 || binary.LittleEndian.Uint16(ICO[2:4]) != 1 {
		return nil, fmt.Errorf("invalid brand icon header")
	}
	count := int(binary.LittleEndian.Uint16(ICO[4:6]))
	if count == 0 || len(ICO) < 6+16*count {
		return nil, fmt.Errorf("invalid brand icon directory")
	}
	best, bestScore := -1, int(^uint(0)>>1)
	for i := 0; i < count; i++ {
		entry := ICO[6+16*i : 6+16*(i+1)]
		width := int(entry[0])
		if width == 0 {
			width = 256
		}
		score := width - size
		if score < 0 {
			score = -score + 256
		}
		if score < bestScore {
			best, bestScore = i, score
		}
	}
	entry := ICO[6+16*best : 6+16*(best+1)]
	length := uint64(binary.LittleEndian.Uint32(entry[8:12]))
	offset := uint64(binary.LittleEndian.Uint32(entry[12:16]))
	if length == 0 || offset+length > uint64(len(ICO)) {
		return nil, fmt.Errorf("invalid brand icon frame")
	}
	return ICO[offset : offset+length], nil
}
