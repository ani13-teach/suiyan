//go:build windows

package main

import (
	"context"
	"fmt"
	"time"

	"suiyan/asr"
	"suiyan/config"
	"suiyan/injector"
)

type realtimeOutcome struct {
	characters int
	err        error
}

func startRealtimeInput(parent context.Context, provider config.Provider, next func(context.Context) ([]byte, error)) (context.CancelFunc, <-chan realtimeOutcome) {
	ctx, cancel := context.WithTimeout(parent, 100*time.Second)
	done := make(chan realtimeOutcome, 1)
	go func() {
		defer cancel()
		runRealtimeInput(ctx, provider, next, done)
	}()
	return cancel, done
}

func runRealtimeInput(ctx context.Context, provider config.Provider, next func(context.Context) ([]byte, error), done chan<- realtimeOutcome) {
	result := realtimeOutcome{}
	defer func() {
		if recover() != nil {
			result.err = fmt.Errorf("实时识别处理失败")
		}
		done <- result
	}()
	result.err = asr.RunTencentRealtime(ctx, provider, next, func(text string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := injector.Paste(text); err != nil {
			return fmt.Errorf("实时识别文字输入失败")
		}
		result.characters += len([]rune(text))
		return nil
	})
}
