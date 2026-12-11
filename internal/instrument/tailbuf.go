package instrument

import "sync"

// tailBuffer keeps the last max bytes written to it, so long outputs don't grow memory
type tailBuffer struct {
	mu        sync.Mutex
	max       int
	buf       []byte
	isTrimmed bool
}

func newTailBuffer(limit int) *tailBuffer {
	return &tailBuffer{max: limit}
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.max; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
		t.isTrimmed = true
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.isTrimmed {
		return "[output trimmed]\n" + string(t.buf)
	}
	return string(t.buf)
}
