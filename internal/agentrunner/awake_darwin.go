//go:build darwin

package agentrunner

import (
	"os"
	"os/exec"
	"strconv"
	"sync"
)

// awakeGuard prevents macOS from idle-sleeping while at least one local agent task is active.
type awakeGuard struct {
	mu   sync.Mutex
	refs int
	cmd  *exec.Cmd
}

func newAwakeGuard() *awakeGuard {
	return &awakeGuard{}
}

// Acquire increments the active task count and starts caffeinate on the 0->1 transition.
func (g *awakeGuard) Acquire() func() {
	g.mu.Lock()
	g.refs++
	if g.refs == 1 && g.cmd == nil {
		// -i prevents idle sleep; -w ties caffeinate's lifetime to this daemon PID.
		cmd := exec.Command("caffeinate", "-i", "-w", strconv.Itoa(os.Getpid()))
		if err := cmd.Start(); err == nil {
			g.cmd = cmd
			go func(c *exec.Cmd) { _ = c.Wait() }(cmd)
		}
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
			if g.refs == 0 && g.cmd != nil {
				if g.cmd.Process != nil {
					_ = g.cmd.Process.Kill()
				}
				g.cmd = nil
			}
		})
	}
}
