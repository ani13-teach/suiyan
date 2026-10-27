//go:build windows

// 本文件已拆分：
//   - winmm_backend.go：WinMM 常驻采集回退后端
//   - wasapi_backend.go：WASAPI 共享模式常驻采集主后端
//   - recorder.go / ring.go / resample.go / wav.go：纯 Go 监督器与缓冲/转换
package recorder
