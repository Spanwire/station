package agent

import (
	"cmp"
	"maps"
	"slices"
	"sync"
)

// Buffer keeps the last lines of a process, and the pinned ones however old, and hands them to followers.
type Buffer struct {
	mu     sync.Mutex
	cond   *sync.Cond
	lines  []Line
	bytes  int
	last   int64
	closed bool
	pinned map[int64]Line
}

// NewBuffer is an empty buffer.
func NewBuffer() *Buffer {
	b := &Buffer{pinned: map[int64]Line{}}
	b.cond = sync.NewCond(&b.mu)
	return b
}

// Pin keeps the line seq until Unpin, and hands it to every follower that starts after it.
func (b *Buffer) Pin(seq int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.pinned[seq]; ok {
		return nil
	}
	i, ok := slices.BinarySearchFunc(b.lines, seq, func(l Line, s int64) int { return cmp.Compare(l.Seq, s) })
	if !ok {
		return ErrNotKept
	}
	b.pinned[seq] = b.lines[i]
	if len(b.pinned) > MaxPinned {
		delete(b.pinned, slices.Min(slices.Collect(maps.Keys(b.pinned))))
	}
	return nil
}

// Unpin lets a pinned line go.
func (b *Buffer) Unpin(seq int64) {
	b.mu.Lock()
	delete(b.pinned, seq)
	b.mu.Unlock()
}

// pinnedUpTo is the pinned lines up to seq, oldest first. With b.mu held.
func (b *Buffer) pinnedUpTo(seq int64) []Line {
	var out []Line
	for s, l := range b.pinned {
		if s <= seq {
			out = append(out, l)
		}
	}
	slices.SortFunc(out, func(x, y Line) int { return cmp.Compare(x.Seq, y.Seq) })
	return out
}

// Append adds a line and returns its seq.
func (b *Buffer) Append(data []byte) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.last++
	b.lines = append(b.lines, Line{Seq: b.last, Data: data})
	b.bytes += len(data)
	for len(b.lines) > 1 && (len(b.lines) > KeepLines || b.bytes > KeepBytes) {
		b.bytes -= len(b.lines[0].Data)
		b.lines[0] = Line{}
		b.lines = b.lines[1:]
	}
	b.cond.Broadcast()
	return b.last
}

// Close says no line will follow.
func (b *Buffer) Close() {
	b.mu.Lock()
	b.closed = true
	b.cond.Broadcast()
	b.mu.Unlock()
}

// Last is the seq of the newest line.
func (b *Buffer) Last() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.last
}

// Follow delivers the pinned lines up to afterSeq, then the lines after afterSeq and every new one, until the buffer
// is closed and drained or stop is called. A follower that falls more than the buffer behind continues at the
// oldest line kept, after the pinned lines it skipped.
func (b *Buffer) Follow(afterSeq int64) (<-chan Line, func()) {
	ch := make(chan Line, 64)
	quit := make(chan struct{})
	var once sync.Once
	stop := func() {
		once.Do(func() {
			close(quit)
			b.mu.Lock()
			b.cond.Broadcast()
			b.mu.Unlock()
		})
	}
	go b.follow(afterSeq, ch, quit)
	return ch, stop
}

// follow sends the pinned lines up to afterSeq, then every line after it as it comes, until quit or the buffer
// is closed and read to its end; it closes ch.
func (b *Buffer) follow(afterSeq int64, ch chan<- Line, quit <-chan struct{}) {
	defer close(ch)
	cursor := afterSeq
	b.mu.Lock()
	early := b.pinnedUpTo(afterSeq)
	b.mu.Unlock()
	if !send(ch, quit, early, &cursor) {
		return
	}
	cursor = afterSeq
	for {
		batch, ok := b.after(cursor, quit)
		if !ok {
			return
		}
		if !send(ch, quit, batch, &cursor) {
			return
		}
		if len(batch) == 0 { // everything after the cursor fell out of the buffer
			b.mu.Lock()
			cursor = b.last
			b.mu.Unlock()
		}
	}
}

// after waits for lines after cursor and returns them, pinned ones the buffer no longer reaches first; false
// once quit or the buffer is closed and read to its end.
func (b *Buffer) after(cursor int64, quit <-chan struct{}) ([]Line, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for b.last <= cursor && !b.closed && !stopped(quit) {
		b.cond.Wait()
	}
	if stopped(quit) || (b.last <= cursor && b.closed) {
		return nil, false
	}
	var batch []Line
	for _, l := range b.pinnedUpTo(b.lines[0].Seq - 1) {
		if l.Seq > cursor {
			batch = append(batch, l)
		}
	}
	for _, l := range b.lines {
		if l.Seq > cursor {
			batch = append(batch, l)
		}
	}
	return batch, true
}

// send sends lines on ch, noting each one's seq in cursor; false once quit.
func send(ch chan<- Line, quit <-chan struct{}, lines []Line, cursor *int64) bool {
	for _, l := range lines {
		select {
		case ch <- l:
			*cursor = l.Seq
		case <-quit:
			return false
		}
	}
	return true
}

func stopped(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}
