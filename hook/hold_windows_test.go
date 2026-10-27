//go:build windows

package hook

import (
	"context"
	"testing"
	"time"
)

func TestHoldGateIgnoresTap(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	events := make(chan Event, 2)
	gate := newHoldGate(time.Hour)
	gate.press(ctx, events)
	gate.release(events)
	assertNoEvent(t, events)
}

func TestHoldGateEmitsOnePairAfterActivation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	events := make(chan Event, 4)
	gate := newHoldGate(0)
	gate.press(ctx, events)
	gate.press(ctx, events) // Windows may repeat WM_KEYDOWN while a key is held.

	if event := receiveEvent(t, events); !event.Down {
		t.Fatalf("first event = %#v, want key down", event)
	}

	gate.release(events)
	if event := receiveEvent(t, events); event.Down {
		t.Fatalf("second event = %#v, want key up", event)
	}
	assertNoEvent(t, events)
}

func TestHoldActivationDelay(t *testing.T) {
	if holdActivationDelay != 200*time.Millisecond {
		t.Fatalf("hold activation delay = %v, want 200ms", holdActivationDelay)
	}
}

func receiveEvent(t *testing.T, events <-chan Event) Event {
	t.Helper()
	select {
	case event := <-events:
		return event
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for hotkey event")
		return Event{}
	}
}

func assertNoEvent(t *testing.T, events <-chan Event) {
	t.Helper()
	select {
	case event := <-events:
		t.Fatalf("unexpected hotkey event: %#v", event)
	case <-time.After(25 * time.Millisecond):
	}
}
