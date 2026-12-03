module suiyan

go 1.26.5

require (
	github.com/go-ole/go-ole v1.3.0
	github.com/gorilla/websocket v1.5.3
	github.com/moutend/go-wca v0.3.0
	golang.org/x/sys v0.1.0
)

// go-wca 锁定的 go-ole v1.2.6 依赖过旧的 golang.org/x/sys（需网络下载）。
// 此处统一替换为本地已缓存、API 兼容的稳定版本。
replace github.com/go-ole/go-ole => github.com/go-ole/go-ole v1.3.0

replace golang.org/x/sys => golang.org/x/sys v0.47.0
