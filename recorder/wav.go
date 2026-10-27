package recorder

import "encoding/binary"

// wav 为 PCM 数据加上 44 字节 RIFF/WAVE 头。
func wav(pcm []byte, sampleRate, channels, bits int) []byte {
	data := make([]byte, 44+len(pcm))
	copy(data[0:4], "RIFF")
	binary.LittleEndian.PutUint32(data[4:8], uint32(36+len(pcm)))
	copy(data[8:12], "WAVE")
	copy(data[12:16], "fmt ")
	binary.LittleEndian.PutUint32(data[16:20], 16) // fmt 块大小
	binary.LittleEndian.PutUint16(data[20:22], 1)  // PCM
	binary.LittleEndian.PutUint16(data[22:24], uint16(channels))
	binary.LittleEndian.PutUint32(data[24:28], uint32(sampleRate))
	binary.LittleEndian.PutUint32(data[28:32], uint32(sampleRate*channels*bits/8))
	binary.LittleEndian.PutUint16(data[32:34], uint16(channels*bits/8))
	binary.LittleEndian.PutUint16(data[34:36], uint16(bits))
	copy(data[36:40], "data")
	binary.LittleEndian.PutUint32(data[40:44], uint32(len(pcm)))
	copy(data[44:], pcm)
	return data
}
