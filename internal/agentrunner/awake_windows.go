//go:build windows

package agentrunner

import (
	"sync"
	"syscall"
)

const (
	esContinuous     = 0x80000000
	esSystemRequired = 0x00000001
)

var (
	kernel32DLL             = syscall.NewLazyDLL("kernel32.dll")
	procSetThreadExecState  = kernel32DLL.NewProc("SetThreadExecutionState")
)

type awakeGuard struct {
	mu   sync.Mutex
	refs int
}

func newAwakeGuard() *awakeGuard {
	return &awakeGuard{}
}

func (g *awakeGuard) Acquire() func() {
	g.mu.Lock()
	g.refs++
	if g.refs == 1 {
		_, _, _ = procSetThreadExecState.Call(uintptr(esContinuous | esSystemRequired))
	}
	g.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			if g.refs > 0 {
				g.refs--
			}
			if g.refs == 0 {
				_, _, _ = procSetThreadExecState.Call(uintptr(esContinuous))
			}
		})
	}
}
