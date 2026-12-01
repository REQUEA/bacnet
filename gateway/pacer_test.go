package gateway

import (
	"slices"
	"sync"
	"testing"
	"time"
)

func TestPacer(t *testing.T) {
	p := newPacer()

	// No interval: sent at once.
	sent := false
	p.schedule("a", func() { sent = true })
	if !sent {
		t.Fatal("message not sent at once without an interval")
	}

	const interval = 40 * time.Millisecond
	p.setInterval(interval)
	var mu sync.Mutex
	var times []time.Time
	var keys []string
	send := func(key string) func() {
		return func() {
			mu.Lock()
			defer mu.Unlock()
			times = append(times, time.Now())
			keys = append(keys, key)
		}
	}
	for _, k := range []string{"a", "b", "a", "c"} { // the second "a" is still waiting
		p.schedule(k, send(k))
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		p.mu.Lock()
		running := p.running
		p.mu.Unlock()
		if !running || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(keys, []string{"a", "b", "c"}) {
		t.Errorf("sent %v, want [a b c]", keys)
	}
	for i := 1; i < len(times); i++ {
		if gap := times[i].Sub(times[i-1]); gap < interval*9/10 {
			t.Errorf("messages %d and %d sent %v apart, want at least %v", i-1, i, gap, interval)
		}
	}
}
