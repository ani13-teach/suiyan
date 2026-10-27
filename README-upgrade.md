# MiMo Voice 升级/运维说明（README-upgrade）

本文档面向升级与运维场景，说明本版本（2.0.0.0）的运行机制、构建/签名流程、
验收方法与回滚备份路径。不含任何密钥或 API Key 信息。

---

## 1. 后台启动

- 可执行文件为 **windowsgui 子系统**（构建参数 `-H=windowsgui`），双击或由
  计划任务/自启动拉起时**不出现控制台窗口**，仅在系统托盘显示图标。
- 启动即常驻：托盘图标（`MimoVoiceTrayWindow` 窗口类）、全局键盘钩子、
  常驻音频采集三部分同时就绪；设置页为本地 HTTP 服务
  （`127.0.0.1` 随机端口，见 `mimo-voice.log` 中 `settings ready at ...` 行）。
- 语音输入手势：**按住右 Alt 约 200ms** 后开始录音，松开即结束并自动
  识别 + **Unicode 注入**到当前焦点窗口（经 `SendInput` 直接注入 UTF-16，
  **不读取、不清空、不恢复剪贴板**）；超长录音（`max_record_sec`，上限 60s）自动截断。
- 退出方式：托盘菜单退出，或结束进程 `mimo-voice.exe`。

## 2. 单实例

- 基于**用户 SID 命名的命名互斥体** `MimoVoice.SingleInstance.<SID>` 保证
  同一 Windows 用户同时只有一个实例。
- 第二实例启动时会向已运行实例的托盘窗口发送唤醒消息（打开设置页），
  然后立即退出，**不会**创建第二套钩子/麦克风/录音。
- 影响：升级时先退出旧实例，再启动新实例，否则新实例只会唤醒旧实例。

## 3. 采集：WASAPI（事件驱动）+ WinMM 回退

- 常驻采集 supervisor 按 **WASAPI → WinMM** 顺序选择后端，失败自动回退，
  单引擎失败后冷却 30s，每 5s 周期重试；设备失效
  （`AUDCLNT_E_DEVICE_INVALIDATED` / `AUDCLNT_E_ENDPOINT_CREATE_FAILED` /
  `AUDCLNT_E_SERVICE_NOT_RUNNING`）会重建流。
- WASAPI 为共享模式**事件驱动**：`Initialize` 携带
  `AUDCLNT_STREAMFLAGS_EVENTCALLBACK`，配合 `CreateEvent` +
  `SetEventHandle`；等待循环每次最多阻塞 100ms（可定期检查退出/停滞），
  事件触发后一次性排空所有待处理包。数据停滞超过 3s 判定设备失效。
- 格式：首选精确 **16kHz / mono / PCM16**（引擎可直通时零转换）；
  失败则按设备混音格式采集，经转换器下混/位深转换/重采样为 16kHz mono PCM16。
- 静音包（`AUDCLNT_BUFFERFLAGS_SILENT` 或空指针）按帧数写入等长静音，
  保证录音时间轴连续。

## 4. 环形缓冲

- 常驻采集持续写入 **120 秒** 的 PCM16 mono 环形缓冲
  （`RingCapacityBytes = 16000×1×2×120`，约 3.66MB，覆盖最旧数据）。
- `Start`/`Stop` 只做 O(1) 区间快照（记录写入字节计数），不阻塞采集、
  不与下一次录音产生竞态；`config.json` 中 `max_record_sec` 会被
  clamp 到 60s（缓冲能力以内）。

## 5. 自启动

- 通过 **HKCU 当前用户 Run 键**实现，无需管理员权限：
  `HKEY_CURRENT_USER\Software\Microsoft\Windows\CurrentVersion\Run`
  值名 `MimoVoice`，值为 `"<exe绝对路径>" --autostart`（路径含空格时加引号）。
- 仅 `--autostart`（登录启动）时应用 `startup_delay_sec` 延迟（默认 5s），
  普通手动启动不延迟。
- 设置页中关闭“开机启动”会删除该值；程序启动时也会校正该值与配置一致。

## 6. 日志轮转

- 日志文件：可执行文件同目录 `mimo-voice.log`。
- 按大小轮转：默认 **5MB × 5 个文件**（`log_max_mb` / `log_max_files` 可配）。
- 日志自动**脱敏**：Bearer Token、`api_key`/`authorization`/`secret`/
  `token`/`password` 等键值、base64 音频载荷均替换为 `<redacted>`；
  单行超过 2048 字符截断。
- 排障：查看 `mimo-voice.log` 中 `warm: ready in ..., backend=wasapi|winmm`、
  `capture stalled`、`device lost`、`settings ready at` 等关键行。

## 7. 构建与签名（build.bat）

```bat
cmd /c build.bat
```

脚本为纯 ASCII Windows batch，全程只生成 **mimo-voice.candidate.exe**，
**绝不覆盖正式 mimo-voice.exe**。步骤：

1. `go-winres make --arch amd64 --out rsrc`：由 `winres/winres.json`
   生成版本资源 `rsrc_windows_amd64.syso`（版本 2.0.0.0）。
2. `go fmt ./...`
3. `go vet -unsafeptr=false ./...`：
   **豁免说明**：`-unsafeptr=false` 仅关闭 `unsafeptr` 分析器——本项目在
   `recorder/wasapi_backend.go`（`CoTaskMemFree` 直接 syscall）与
   `singleinstance`、`injector`、`hook` 等处**刻意使用 `unsafe.Pointer` 与 syscall**，
   属固有用法；**其余所有 vet 检查仍然执行**。
4. `go test -count=1 ./...`（不使用测试缓存）
5. `CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -H=windowsgui"`
   构建 `mimo-voice.candidate.exe`（纯 Go，无 CGO/MinGW 依赖）。
6. 可选签名：
   - `set MIMO_PFX=C:\path\cert.pfx`（可选 `set MIMO_PFX_PASSWORD=...`）
   - 或 `set MIMO_CERT_THUMBPRINT=...`（当前用户证书存储）
   - 使用 `signtool sign /f "路径" /p "密码" /fd SHA256 /tr ... /td SHA256`
     签名；路径/密码含空格时由引号正确处理。
   - **未配置签名参数**（`MIMO_PFX`/`MIMO_CERT_THUMBPRINT` 均未设置）时：
     `signtool` 不在 PATH 或未配置证书 → 输出明确提示 `UNSIGNED`，
     脚本仍以 **0** 退出（本地开发/自用构建正常完成）。
   - **已配置 `MIMO_PFX` 或 `MIMO_CERT_THUMBPRINT`** 时：`signtool` 缺失
     或签名失败属于**硬错误**（非 0 退出），防止把未签名候选误当作已签名发布。

退出码：全部成功为 0；`go-winres`/`gofmt`/`vet`/`test`/`build` 任一失败即
非 0 退出；**已配置签名参数时**，`signtool` 缺失或签名失败同样非 0 退出；
未配置签名参数时的未签名构建退出码为 0。

## 8. 验收（升级前必须完成）

1. `go test -count=1 ./...` 全绿（含事件驱动等待/排空/停滞检测单测）。
2. `cmd /c build.bat` 退出码为 **0**，且 `mimo-voice.candidate.exe` 存在。
3. 版本信息确认为 **2.0.0.0**：
   ```powershell
   (Get-Item .\mimo-voice.candidate.exe).VersionInfo | Format-List FileVersion,ProductVersion
   ```
4. 手动冒烟（不要求时可不做，但强烈建议）：
   - 退出旧实例；运行 `mimo-voice.candidate.exe`；
   - 托盘出现图标、有启动提示音；`mimo-voice.log` 出现
     `warm: ready in ..., backend=wasapi`（无声卡环境应为 `backend=winmm`）；
   - 按住右 Alt 说话，松手后文本以 Unicode 注入方式出现在焦点窗口，
     且剪贴板内容保持不变（完整支持中文与非 BMP 字符）；
   - 再次启动 candidate：第二实例应唤醒第一实例并退出（单实例生效）；
   - 托盘菜单退出，确认进程结束、`mimo-voice.log` 出现 `exit`。

## 9. 回滚与备份路径

升级前备份（建议保留至少两个版本）：

| 路径 | 说明 |
| --- | --- |
| `mimo-voice.exe` | 当前正式版，**升级前复制为 `mimo-voice.exe.bak-YYYYMMDD-HHMMSS`** |
| `mimo-voice.previous.exe` | 上一正式版（若存在） |
| `mimo-voice.candidate.exe` | 本次构建候选，验证通过前勿覆盖正式版 |
| `config.json.bak-YYYYMMDD-HHMMSS` | `config.json` 为**无效 JSON** 时程序自动备份重建（启动时生成）；普通 I/O / 迁移写回错误**不会**改动或重建配置文件，仅报告日志 |

回滚步骤：

1. 托盘退出（或结束 `mimo-voice.exe` 进程）；
2. 用备份的 `mimo-voice.exe.bak-*` 覆盖 `mimo-voice.exe`；
3. 重新启动并确认日志正常；
4. 确认无误后再清理备份与 `mimo-voice.candidate.exe`。

> 注意：升级/回滚过程中不要同时运行新旧两个版本——单实例机制会使
> 后启动者唤醒先启动者并退出，造成“版本没变”的假象。
