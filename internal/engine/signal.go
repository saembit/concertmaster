package engine

import "sync"

// broadcast wakes every waiter at once: waiters take the current channel, a broadcast closes it
// and installs a fresh one. Waking without new work is harmless, waiters just look again
type broadcast struct {
	mu sync.Mutex
	ch chan struct{}
}

func newBroadcast() *broadcast {
	return &broadcast{ch: make(chan struct{})}
}

func (b *broadcast) wait() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ch
}

func (b *broadcast) notify() {
	b.mu.Lock()
	defer b.mu.Unlock()
	close(b.ch)
	b.ch = make(chan struct{})
}

// QueueChanged returns a channel that closes the next time parts may have become leasable.
// Take a fresh channel before every look at the queue, or a wake can be missed
func (e *Engine) QueueChanged() <-chan struct{} {
	return e.queue.wait()
}

// wakeIf notifies lease waiters after a write that may have queued parts, when it committed
func (e *Engine) wakeIf(err error) error {
	if err == nil {
		e.queue.notify()
	}
	return err
}
