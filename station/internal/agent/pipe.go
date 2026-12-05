package agent

import "sync"

// Pipe hands items from a reader to a consumer without ever blocking the reader: a session's reader must keep
// reading (the answers to the station's own requests come on the same stream) while nobody consumes yet.
type Pipe struct {
	mu     sync.Mutex
	cond   *sync.Cond
	queue  []Item
	closed bool
	out    chan Item
}

// NewPipe starts a pipe; Out delivers what Put adds, in order, and is closed after Close once drained.
func NewPipe() *Pipe {
	p := &Pipe{out: make(chan Item)}
	p.cond = sync.NewCond(&p.mu)
	go p.run()
	return p
}

func (p *Pipe) run() {
	defer close(p.out)
	for {
		p.mu.Lock()
		for len(p.queue) == 0 && !p.closed {
			p.cond.Wait()
		}
		if len(p.queue) == 0 {
			p.mu.Unlock()
			return
		}
		it := p.queue[0]
		p.queue[0] = Item{}
		p.queue = p.queue[1:]
		p.mu.Unlock()
		p.out <- it
	}
}

// Put adds an item; after Close it is dropped.
func (p *Pipe) Put(it Item) {
	p.mu.Lock()
	if !p.closed {
		p.queue = append(p.queue, it)
		p.cond.Signal()
	}
	p.mu.Unlock()
}

// Close ends the pipe once what is queued is delivered.
func (p *Pipe) Close() {
	p.mu.Lock()
	p.closed = true
	p.cond.Signal()
	p.mu.Unlock()
}

// Out is the consumer's end.
func (p *Pipe) Out() <-chan Item { return p.out }
