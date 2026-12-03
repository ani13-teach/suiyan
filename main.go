//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"suiyan/applog"
	"suiyan/asr"
	"suiyan/autostart"
	"suiyan/config"
	"suiyan/hook"
	"suiyan/injector"
	"suiyan/overlay"
	"suiyan/recorder"
	"suiyan/singleinstance"
	"suiyan/state"
	"suiyan/tray"
	"suiyan/web"
)

var beepProc = syscall.NewLazyDLL("kernel32.dll").NewProc("Beep")

func beep(freq, duration int) {
	_, _, _ = beepProc.Call(uintptr(freq), uintptr(duration))
}

// 录音状态机（单一状态，仅在输入循环内变更，天然无竞态）。
const (
	recIdle = iota
	recRecording
)

func main() {
	log.Printf("start: main")
	exe, err := os.Executable()
	if err != nil {
		log.Fatal(err)
	}
	root := filepath.Dir(exe)

	autostartFlag := false
	for _, arg := range os.Args[1:] {
		if arg == "--autostart" || arg == "-autostart" {
			autostartFlag = true
		}
	}

	// 配置：仅对“明确无效的 JSON”做备份重建；
	// 普通 I/O / 迁移写回错误直接报告，绝不擅自重建或移动配置文件。
	cfgPath := filepath.Join(root, "config.json")
	store, err := config.Open(cfgPath)
	if err != nil {
		if errors.Is(err, config.ErrInvalidConfig) {
			backup := uniqueBackupPath(cfgPath)
			if rerr := os.Rename(cfgPath, backup); rerr != nil {
				log.Printf("config: %v（备份到 %s 失败：%v）", err, backup, rerr)
			} else {
				log.Printf("config: %v，已备份为 %s", err, backup)
			}
			store, err = config.Open(cfgPath)
			if err != nil {
				log.Fatal(err)
			}
		} else {
			// I/O 或迁移写回错误：不触碰磁盘上的配置文件，
			// 报告后以内存默认配置运行（后续设置保存仍可写回）。
			log.Printf("config: %v（配置文件未改动，本次以默认配置运行）", err)
			store = config.DefaultStore(cfgPath)
		}
	}
	cfg := store.Get()

	// 日志：按大小轮转 + 密钥脱敏 + 长行截断
	logWriter, err := applog.New(filepath.Join(root, "suiyan.log"), cfg.LogMaxMB, cfg.LogMaxFiles)
	if err != nil {
		log.Printf("applog: %v（使用默认日志）", err)
	} else {
		defer logWriter.Close()
		log.SetOutput(logWriter)
	}
	log.Printf("start: log ready (rotate %dMB x %d)", cfg.LogMaxMB, cfg.LogMaxFiles)

	phase := state.New()

	// 登录启动延迟：仅 --autostart 参数时生效
	if autostartFlag && cfg.StartupDelaySec > 0 {
		log.Printf("autostart: 延迟 %ds 后启动", cfg.StartupDelaySec)
		time.Sleep(time.Duration(cfg.StartupDelaySec) * time.Second)
	}

	// 单实例：用户范围 mutex；第二实例唤醒现有实例后立即退出
	inst, err := singleinstance.Acquire()
	if errors.Is(err, singleinstance.ErrAlreadyRunning) {
		log.Printf("single instance: 已有实例在运行")
		if singleinstance.WakeExisting(tray.WindowClassName, tray.WakeMessage) {
			log.Printf("single instance: 已通知现有实例打开设置")
		} else {
			log.Printf("single instance: 未找到现有实例窗口")
		}
		inst.Release() // 第二实例持有的 mutex 句柄立即释放
		return         // 不创建第二套 hook/麦克风
	}
	if err != nil {
		log.Fatalf("single instance: %v", err)
	}
	defer inst.Release()
	log.Printf("start: single instance acquired")

	// 保持配置与 HKCU Run 一致，并迁移本应用的旧启动项。
	if cfg.StartWithWindows {
		if err := autostart.Apply(exe, true); err != nil {
			log.Printf("autostart apply: %v", err)
		}
	} else if _, enabled, err := autostart.IsEnabled(); err == nil && enabled {
		if err := autostart.Apply(exe, false); err != nil {
			log.Printf("autostart remove: %v", err)
		}
	}

	beep(880, 60) // 立即的启动反馈，不等待设备预热
	log.Printf("start: beep done")

	// 设置页（先于一切阻塞步骤）
	settings := web.New(store, func(cfg config.Config) error {
		return autostart.Apply(exe, cfg.StartWithWindows)
	})
	if err := settings.Start(); err != nil {
		log.Fatal(err)
	}
	defer settings.Close(context.Background())
	log.Printf("start: settings ready at %s", settings.URL())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 托盘：状态更新在其消息线程串行执行；窗口尽早创建以便第二实例 Wake
	statusTray := tray.New(func() {
		if err := settings.Open(); err != nil {
			log.Printf("open settings: %v", err)
		}
	}, cancel)
	statusTray.SetStatus(phase.Display())

	// 常驻采集：WASAPI 优先，WinMM 回退，设备失效自动重建
	rec := recorder.New()
	recordingUI, overlayErr := overlay.Open(ctx, rec.Level)
	if overlayErr != nil {
		log.Printf("overlay: %v", overlayErr)
	} else {
		defer recordingUI.Close()
	}
	rec.SetStateCallback(func(s recorder.State) {
		if s.Ready {
			phase.Set(state.Ready, s.Backend)
		} else {
			phase.Set(state.Degraded, s.Detail)
		}
		statusTray.SetStatus(phase.Display())
	})
	defer rec.Close()

	// 异步预热：托盘/热键不被同步麦克风预热阻塞
	go func() {
		phase.Set(state.Warming, "")
		statusTray.SetStatus(phase.Display())
		warmStart := time.Now()
		warmCtx, warmCancel := context.WithTimeout(ctx, 12*time.Second)
		defer warmCancel()
		if err := rec.Warm(warmCtx); err != nil {
			log.Printf("warm: %v（后台继续重试）", err)
		} else {
			log.Printf("warm: ready in %v, backend=%s", time.Since(warmStart), rec.Backend())
		}
	}()

	// 键盘钩子：失败自动重启，不影响托盘常驻
	events := make(chan hook.Event, 8)
	go runHookLoop(ctx, events, statusTray)

	go runInputLoop(ctx, rec, store, events, statusTray, recordingUI)

	log.Printf("start: ready")
	if err := statusTray.Run(ctx); err != nil {
		log.Printf("tray: %v", err)
	}
	phase.Set(state.Stopping, "")
	log.Printf("exit")
}

// backupReserved 记录本进程已分配出去的备份名，保证同秒内多次调用也不会撞名。
var (
	backupMu       sync.Mutex
	backupReserved = map[string]struct{}{}
)

// uniqueBackupPath 生成带时间戳的备份名（path.bak-YYYYMMDD-HHMMSS）；
// 磁盘已存在或本进程已分配时追加序号，保证绝不覆盖旧备份。
func uniqueBackupPath(path string) string {
	backupMu.Lock()
	defer backupMu.Unlock()
	base := path + ".bak-" + time.Now().Format("20060102-150405")
	for i := 1; ; i++ {
		cand := base
		if i > 1 {
			cand = fmt.Sprintf("%s-%d", base, i)
		}
		if _, err := os.Stat(cand); os.IsNotExist(err) {
			if _, dup := backupReserved[cand]; !dup {
				backupReserved[cand] = struct{}{}
				return cand
			}
		}
	}
}

// runHookLoop 运行键盘钩子，出错时指数退避重试。
func runHookLoop(ctx context.Context, events chan<- hook.Event, status *tray.Tray) {
	backoff := time.Second
	for {
		err := hook.Run(ctx, events)
		if ctx.Err() != nil {
			return
		}
		log.Printf("keyboard hook: %v（%v 后重试）", err, backoff)
		status.SetStatus("降级：热键异常")
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

// runInputLoop 是唯一的录音状态机：
//   - Start/Stop 都在本循环内同步执行（Stop 仅做缓冲快照，毫秒级），
//     不存在 Stop 与下一次 Start 的异步竞态；
//   - 预热期间按住的按键不会产生空录音，也不会误停下一次；
//   - 超长录音由循环内定时器强制结束。
func runInputLoop(ctx context.Context, rec *recorder.Recorder, store *config.Store, events <-chan hook.Event, status *tray.Tray, recordingUI *overlay.Window) {
	if recordingUI != nil {
		defer recordingUI.Hide()
	}
	client := asr.NewClient()
	mode := recIdle
	var timer *time.Timer
	var timerC <-chan time.Time
	var liveCancel context.CancelFunc
	var liveDone <-chan realtimeOutcome
	defer func() {
		if liveCancel != nil {
			liveCancel()
		}
	}()
	stopTimer := func() {
		if timer != nil {
			timer.Stop()
			timer = nil
		}
		timerC = nil
	}
	for {
		select {
		case <-ctx.Done():
			stopTimer()
			return
		case result := <-liveDone:
			liveCancel()
			liveCancel, liveDone = nil, nil
			if mode == recRecording {
				_, _ = rec.Stop()
				mode = recIdle
				stopTimer()
				if recordingUI != nil {
					recordingUI.Hide()
				}
			}
			if result.err != nil {
				status.SetStatus("实时识别失败")
				log.Printf("realtime ASR: %v", result.err)
				beep(220, 120)
			} else if result.characters == 0 {
				status.SetStatus("未识别到文字")
			} else {
				status.SetStatus(fmt.Sprintf("完成（%d 字）", result.characters))
				beep(1500, 90)
			}
		case <-timerC:
			// 达到最长录音时限，强制结束
			if mode == recRecording {
				mode = recIdle
				stopTimer()
				if recordingUI != nil {
					recordingUI.Hide()
				}
				audio, stopErr := rec.Stop()
				if liveDone != nil {
					status.SetStatus("等待实时识别结果")
				} else {
					go transcribe(audio, stopErr, client, store, status)
				}
			}
		case event := <-events:
			if event.Down {
				if mode != recIdle || liveDone != nil {
					continue
				}
				cfg := store.Get()
				provider, providerErr := cfg.ActiveProvider()
				if providerErr != nil {
					status.SetStatus("请配置供应商")
					continue
				}
				if provider.Type == config.TencentRealtime {
					if err := asr.ValidateTencentProvider(provider); err != nil {
						status.SetStatus(err.Error())
						beep(220, 120)
						continue
					}
				}
				if !rec.Ready() {
					status.SetStatus("设备准备中")
					beep(220, 120)
					log.Printf("record start ignored: recorder not ready")
					continue
				}
				if err := rec.Start(); err != nil {
					status.SetStatus("录音失败")
					log.Printf("record start: %v", err)
					continue
				}
				mode = recRecording
				if provider.Type == config.TencentRealtime {
					stream, err := rec.Stream()
					if err != nil {
						_, _ = rec.Stop()
						mode = recIdle
						status.SetStatus("实时录音启动失败")
						continue
					}
					liveCancel, liveDone = startRealtimeInput(ctx, provider, stream.Next)
				}
				stopTimer()
				delay := time.Duration(store.Get().MaxRecordSec) * time.Second
				timer = time.NewTimer(delay)
				timerC = timer.C
				status.SetStatus("正在录音")
				if recordingUI != nil {
					recordingUI.Show()
				}
				beep(900, 70) // 开始录音反馈
				continue
			}
			// Up：仅当本循环处于录音态时才结束，避免误停
			if mode != recRecording {
				continue
			}
			stopTimer()
			mode = recIdle
			if recordingUI != nil {
				recordingUI.Hide()
			}
			audio, stopErr := rec.Stop()
			if liveDone != nil {
				status.SetStatus("等待实时识别结果")
			} else {
				go transcribe(audio, stopErr, client, store, status)
			}
		}
	}
}

func transcribe(audio []byte, stopErr error, client *asr.Client, store *config.Store, status *tray.Tray) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("transcribe panic: %v\n%s", r, debug.Stack())
			status.SetStatus("处理失败")
		}
	}()
	if stopErr != nil {
		status.SetStatus("录音失败")
		log.Printf("record stop: %v", stopErr)
		return
	}
	if len(audio) <= 48 {
		status.SetStatus("未检测到语音")
		beep(220, 120) // 无语音反馈
		return
	}
	if path := os.Getenv("MIMO_DEBUG_SAVE"); path != "" {
		if err := os.WriteFile(path, audio, 0600); err != nil {
			log.Printf("debug save: %v", err)
		}
	}
	cfg := store.Get()
	provider, err := cfg.ActiveProvider()
	if err != nil {
		status.SetStatus("请配置供应商")
		log.Printf("provider: %v", err)
		return
	}
	status.SetStatus("正在识别")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	text, err := client.Transcribe(ctx, provider, audio, "audio/wav", cfg.Language)
	if err != nil {
		status.SetStatus("识别失败")
		beep(220, 120) // 失败反馈
		log.Printf("ASR: %v", err)
		return
	}
	if text == "" {
		status.SetStatus("未识别到文字")
		beep(220, 120)
		return
	}
	if err := injector.Paste(text); err != nil {
		status.SetStatus("粘贴失败")
		beep(220, 120)
		log.Printf("paste: %v", err)
		return
	}
	status.SetStatus(fmt.Sprintf("完成（%d 字）", len([]rune(text))))
	beep(1500, 90) // 完成反馈
}
