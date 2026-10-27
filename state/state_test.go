package state

import "testing"

func TestInitialPhase(t *testing.T) {
	m := New()
	if p, _ := m.Get(); p != Starting {
		t.Fatalf("initial = %v, want Starting", p)
	}
}

func TestValidTransitions(t *testing.T) {
	m := New()
	seq := []Phase{Warming, Ready, Degraded, Warming, Ready, Stopping}
	for _, want := range seq {
		if !m.Set(want, "") {
			t.Fatalf("transition to %v rejected", want)
		}
		if p, _ := m.Get(); p != want {
			t.Fatalf("phase = %v, want %v", p, want)
		}
	}
}

func TestInvalidTransitions(t *testing.T) {
	m := New()
	if !m.Set(Stopping, "") {
		t.Fatal("Starting -> Stopping should be allowed")
	}
	// Stopping 是终态
	if m.Set(Ready, "") {
		t.Fatal("Stopping -> Ready should be rejected")
	}
	// 跳阶段（Ready -> Starting）应拒绝
	m2 := New()
	m2.Set(Ready, "")
	if m2.Set(Starting, "") {
		t.Fatal("Ready -> Starting should be rejected")
	}
}

func TestWarmingBlockedDuringStopping(t *testing.T) {
	m := New()
	m.Set(Stopping, "")
	if m.Set(Warming, "") {
		t.Fatal("Stopping -> Warming should be rejected")
	}
}

func TestDisplay(t *testing.T) {
	m := New()
	m.Set(Degraded, "no device")
	if got := m.Display(); got != "降级：no device" {
		t.Fatalf("display = %q", got)
	}
	m.Set(Ready, "wasapi")
	if got := m.Display(); got != "就绪：wasapi" {
		t.Fatalf("display = %q", got)
	}
}
