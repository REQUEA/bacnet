package gateway

import (
	"sync"
	"time"
)

// pacer sends the I-Am and I-Have of the gateway's devices one at a time,
// interval apart (ASHRAE 135 H.2.2.2). Its goroutine runs only while
// messages are waiting.
type pacer struct {
	mu       sync.Mutex
	interval time.Duration
	queue    []pacedSend
	keys     map[string]struct{} // keys of the queued messages
	running  bool
}

type pacedSend struct {
	key  string
	send func()
}

func newPacer() *pacer {
	return &pacer{keys: make(map[string]struct{})}
}

func (p *pacer) setInterval(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.interval = d
}

// schedule queues send, unless a message with the same key is already
// waiting. With no interval, it sends at once.
func (p *pacer) schedule(key string, send func()) {
	p.mu.Lock()
	if p.interval <= 0 && !p.running {
		p.mu.Unlock()
		send()
		return
	}
	if _, waiting := p.keys[key]; waiting {
		p.mu.Unlock()
		return
	}
	p.keys[key] = struct{}{}
	p.queue = append(p.queue, pacedSend{key, send})
	start := !p.running
	p.running = true
	p.mu.Unlock()
	if start {
		go p.run()
	}
}

// run sends the queued messages until the queue is empty. It waits the
// interval after the last one too, so that a message queued just then is
// spaced from it as well.
func (p *pacer) run() {
	for {
		p.mu.Lock()
		if len(p.queue) == 0 {
			p.running = false
			p.mu.Unlock()
			return
		}
		next := p.queue[0]
		p.queue = p.queue[1:]
		delete(p.keys, next.key)
		interval := p.interval
		p.mu.Unlock()

		next.send()
		time.Sleep(interval)
	}
}
