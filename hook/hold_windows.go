//go:build windows

package hook

import (
	"context"
	"sync"
	"time"
)

const holdActivationDelay = 200 * time.Millisecond

// holdGate emits one press/release pair only when Right Alt remains held long
// enough to be an intentional voice-input gesture.
type holdGate struct {
	delay time.Duration

	mu     sync.Mutex
	held   bool
	active bool
	cancel chan struct{}
}

func newHoldGate(delay time.Duration) *holdGate {
	return &holdGate{delay: delay}
}

func (g *holdGate) press(ctx context.Context, events chan<- Event) {
	g.mu.Lock()
	if g.held {
		g.mu.Unlock()
		return
	}
	g.held = true
	g.active = false
	cancel := make(chan struct{})
	g.cancel = cancel
	g.mu.Unlock()

	go g.activateAfterHold(ctx, cancel, events)
}

func (g *holdGate) activateAfterHold(ctx context.Context, cancel <-chan struct{}, events chan<- Event) {
	timer := time.NewTimer(g.delay)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return
	case <-cancel:
		return
	case <-timer.C:
	}

	g.mu.Lock()
	defer g.mu.Unlock()
	if ctx.Err() != nil || !g.held || g.cancel != cancel {
		return
	}
	if sendEvent(events, Event{Down: true}) {
		g.active = true
	}
}

func (g *holdGate) release(events chan<- Event) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.held {
		return
	}

	g.held = false
	close(g.cancel)
	g.cancel = nil
	if !g.active {
		return
	}
	g.active = false
	_ = sendEvent(events, Event{Down: false})
}

func sendEvent(events chan<- Event, event Event) bool {
	select {
	case events <- event:
		return true
	default:
		return false
	}
}
