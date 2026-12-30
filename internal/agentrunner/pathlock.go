package agentrunner

import (
	"context"
	"path/filepath"
	"sync"
)

type pathLockEntry struct {
	ch   chan struct{}
	refs int
}

// pathLocker serializes concurrent tasks targeting the same normalized working directory
// while allowing tasks in different directories to run concurrently.
type pathLocker struct {
	mu      sync.Mutex
	entries map[string]*pathLockEntry
}

func newPathLocker() *pathLocker {
	return &pathLocker{
		entries: make(map[string]*pathLockEntry),
	}
}

func canonicalLockKey(dir string) string {
	cleaned := filepath.Clean(dir)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil && resolved != "" {
		return filepath.Clean(resolved)
	}
	return cleaned
}

// Lock acquires an exclusive lock for dir, respecting ctx cancellation while waiting.
func (l *pathLocker) Lock(ctx context.Context, dir string) (func(), error) {
	key := canonicalLockKey(dir)

	l.mu.Lock()
	entry, ok := l.entries[key]
	if !ok {
		entry = &pathLockEntry{ch: make(chan struct{}, 1)}
		l.entries[key] = entry
	}
	entry.refs++
	l.mu.Unlock()

	select {
	case entry.ch <- struct{}{}:
		return func() {
			<-entry.ch
			l.mu.Lock()
			entry.refs--
			if entry.refs == 0 {
				delete(l.entries, key)
			}
			l.mu.Unlock()
		}, nil
	case <-ctx.Done():
		l.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(l.entries, key)
		}
		l.mu.Unlock()
		return nil, ctx.Err()
	}
}
