// Package state 定义应用生命周期阶段机（Starting/Warming/Ready/Degraded/Stopping）。
package state

import "sync"

type Phase int

const (
	Starting Phase = iota
	Warming
	Ready
	Degraded
	Stopping
)

// String 返回中文展示文本。
func (p Phase) String() string {
	switch p {
	case Starting:
		return "启动中"
	case Warming:
		return "预热中"
	case Ready:
		return "就绪"
	case Degraded:
		return "降级"
	case Stopping:
		return "退出中"
	default:
		return "未知"
	}
}

// Machine 是线程安全的状态机：只允许合法迁移，非法迁移被忽略并返回 false。
type Machine struct {
	mu     sync.Mutex
	phase  Phase
	detail string
}

func New() *Machine { return &Machine{phase: Starting} }

// 合法迁移表：旧阶段 → 允许的新阶段集合。
var transitions = map[Phase]map[Phase]bool{
	Starting: {Warming: true, Ready: true, Degraded: true, Stopping: true},
	Warming:  {Ready: true, Degraded: true, Stopping: true},
	Ready:    {Degraded: true, Stopping: true},
	Degraded: {Warming: true, Ready: true, Stopping: true},
	Stopping: {},
}

// Set 尝试迁移到新阶段；detail 为附加说明（如后端名/错误）。
func (m *Machine) Set(p Phase, detail string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !transitions[m.phase][p] {
		return false
	}
	m.phase = p
	m.detail = detail
	return true
}

// Get 返回当前阶段与说明。
func (m *Machine) Get() (Phase, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.phase, m.detail
}

// Display 返回 "阶段（说明）" 展示文本。
func (m *Machine) Display() string {
	p, d := m.Get()
	if d == "" {
		return p.String()
	}
	return p.String() + "：" + d
}
