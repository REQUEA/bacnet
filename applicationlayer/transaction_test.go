package applicationlayer

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
)

type countEvent struct{ n *atomic.Int32 }

func (e countEvent) Exec() { e.n.Add(1) }

// finishEvent ends its transaction, like a final response does.
type finishEvent struct{ t *Transaction }

func (e finishEvent) Exec() { e.t.finish() }

func TestTransactionFinish(t *testing.T) {
	id := NewTransactionID(&bacnet.BACnetAddress{Network: 5, Mac: &bacnet.AbstractMAC{0x01}}, 1)
	tr := newTransaction(&id)
	tr.RequestTimer = NewTransactionTimer(time.Hour, func() {})
	tr.RequestTimer.Start()
	var ran atomic.Int32

	tr.PushEvent(countEvent{&ran})
	tr.PushEvent(finishEvent{&tr})
	tr.PushEvent(countEvent{&ran}) // queued behind the end: never run
	tr.Start()

	select {
	case <-tr.done:
	case <-time.After(time.Second):
		t.Fatal("transaction not finished")
	}
	time.Sleep(20 * time.Millisecond)
	if n := ran.Load(); n != 1 {
		t.Errorf("%d events run, want only the one before the end", n)
	}

	// Pushing after the end neither blocks on the full queue nor panics.
	pushed := make(chan struct{})
	go func() {
		for range 100 {
			tr.PushEvent(countEvent{&ran})
		}
		close(pushed)
	}()
	select {
	case <-pushed:
	case <-time.After(time.Second):
		t.Fatal("PushEvent blocked after the transaction ended")
	}
	tr.finish() // again: no effect
	if !tr.RequestTimer.stopped {
		t.Error("request timer still running after the end")
	}
}
