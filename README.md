# 随言 Suiyan

Windows 托盘语音输入工具。按住右 Alt 说话，松开后调用所选语音识别接口，将文字输入当前窗口。

## 下载与使用

从[本仓库 Releases](https://github.com/ani13-teach/suiyan/releases)获取可用版本。

1. 将程序放到可写的独立文件夹，启动 `suiyan.exe`。
2. 从托盘打开设置，填写供应商的接口地址、API Key 和模型。
3. 将光标放进输入框，按住右 Alt 约 200 毫秒后说话，松开等待识别。
4. 从托盘菜单退出；再次启动程序会打开已有实例的设置页。

默认配置提供小米 MiMo、腾讯混元和腾讯云实时识别，可添加兼容 Chat Completions、Audio Transcriptions 或同步转写协议的接口。识别需要网络及供应商额度。

腾讯云实时识别使用 `Hy-ASR-3.0-preview` 模型，需在设置中填写腾讯云 AppId、SecretId 和 SecretKey。按住右 Alt 时分帧发送语音，已确定的句子立即输入当前窗口；松开后发送剩余音频并等待最终结果。单次录音最长仍为 60 秒，上一段实时识别结束后才能开始下一段。

## 功能

- 全局按键录音，最长 60 秒。
- 录音浮窗和实时麦克风电平。
- 识别后通过 Windows 输入接口写入文字，不使用剪贴板中转。
- 单实例运行、可选登录自启动。
- WASAPI 采集，失败时回退 WinMM。

## 数据与隐私

配置文件 `config.json` 和轮转日志 `suiyan.log` 位于程序目录。配置包含 API Key 及腾讯云 SecretId、SecretKey，应保存在本人可访问的位置。

程序启动后持续采集麦克风并维护内存环形缓冲；按键选定的录音片段发送到所配置的供应商。退出程序可停止采集。

## 构建

需要 Windows、Go 1.26.5 及以上版本，以及 `go-winres`。已安装这些工具后：

~~~bat
git clone https://github.com/ani13-teach/suiyan.git
cd suiyan
build.bat
~~~

脚本运行格式检查、静态检查和测试，生成 `suiyan.candidate.exe`，保留已有正式程序。没有配置签名时生成未签名候选包；配置证书后签名失败会中止。

采集机制、签名和升级回退见[升级与运维说明](README-upgrade.md)。Go 依赖及固定版本见 [go.mod](go.mod)。

## 许可证

项目代码采用 [MIT](LICENSE)，分发程序时附带许可证与依赖的必要声明。MiMo、混元是所对接的第三方服务，本项目独立维护；接口使用遵循对应服务的条款。
