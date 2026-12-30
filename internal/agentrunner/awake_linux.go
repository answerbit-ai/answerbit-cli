//go:build !darwin && !windows

package agentrunner

type awakeGuard struct{}

func newAwakeGuard() *awakeGuard {
	return &awakeGuard{}
}

func (g *awakeGuard) Acquire() func() {
	return func() {}
}
