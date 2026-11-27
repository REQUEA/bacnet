package applicationlayer

import (
	"fmt"
	"sync"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/logger"
	"github.com/REQUEA/bacnet/networklayer"
	"github.com/REQUEA/bacnet/objectmodel"
)

type TransactionID struct {
	Address  *bacnet.BACnetAddress
	InvokeID uint
}

func NewTransactionID(addr *bacnet.BACnetAddress, invokeID uint) TransactionID {
	return TransactionID{
		Address:  addr,
		InvokeID: invokeID,
	}
}

func (i *TransactionID) Equal(o *TransactionID) bool {
	if i.Address != nil && o.Address != nil {
		return i.InvokeID == o.InvokeID && i.Address.Equal(o.Address)
	}
	return i.InvokeID == o.InvokeID && i.Address != o.Address
}

func (i *TransactionID) String() string {
	return fmt.Sprintf("{ Address: %s, InvokeID: %d }", i.Address.String(), i.InvokeID)
}

func (t *Transaction) DuplicateInWindow(seqA uint) bool {
	initialSequenceNumber := t.InitialSequenceNumber % 256
	receivedCount := (t.LastSequenceNumber - initialSequenceNumber) % 256
	if receivedCount == 0 {
		return false
	}
	if receivedCount > ((seqA - initialSequenceNumber) % 256) {
		return true
	}
	return false
}

type Segment struct {
	SequenceNumber uint
	data           []byte
}

type TransactionTimer struct {
	sync.Mutex
	timer     *time.Timer
	value     time.Duration
	stopped   bool
	restarted bool
	onTimeout func()
}

func NewTransactionTimer(value time.Duration, onTimeout func()) *TransactionTimer {
	return &TransactionTimer{
		timer:     nil,
		value:     value,
		stopped:   false,
		restarted: false,
		onTimeout: onTimeout,
	}
}

func (t *TransactionTimer) Start() {
	// Locked so that the callback, Stop and Restart see the timer.
	t.Lock()
	defer t.Unlock()
	if t.timer != nil {
		logger.Error("transaction timer already started")
		return
	}
	t.timer = time.AfterFunc(t.value, func() {
		t.Lock()
		if t.stopped {
			t.Unlock()
			return
		}
		if t.restarted {
			// Restart was called while this routine was started
			t.restarted = false
			t.Unlock()
			return
		}
		t.stopped = true
		t.Unlock()
		// Called without the lock: onTimeout may end the transaction,
		// which stops this timer.
		t.onTimeout()
	})
}

func (t *TransactionTimer) Stop() {
	t.Lock()
	defer t.Unlock()
	if t.timer != nil {
		t.timer.Stop()
	}
	t.stopped = true
}

// Reset stops any running timer and clears internal state, allowing Start to be called again.
func (t *TransactionTimer) Reset() {
	t.Lock()
	defer t.Unlock()
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
	t.stopped = false
	t.restarted = false
}

// Rearm stops the timer if it runs and starts it again for its full
// duration, whether it ran before or not.
func (t *TransactionTimer) Rearm() {
	t.Reset()
	t.Start()
}

// SetDuration sets the duration of the timer's next runs.
func (t *TransactionTimer) SetDuration(d time.Duration) {
	t.Lock()
	defer t.Unlock()
	t.value = d
}

func (t *TransactionTimer) Restart(force bool) bool {
	t.Lock()
	defer t.Unlock()
	result := !t.stopped
	if result || force {
		t.timer.Reset(t.value)
		t.restarted = true
		result = true
	}
	return result
}

type TransactionEvent interface {
	Exec()
}

type Transaction struct {
	ID                    *TransactionID
	Device                *objectmodel.Device
	Source                *bacnet.BACnetAddress
	Dest                  *bacnet.BACnetAddress
	Priority              networklayer.NPDUPriority
	RetryCount            int
	SegmentRetryCount     uint
	DuplicateCount        int
	SentAllSegments       bool
	LastSequenceNumber    uint
	InitialSequenceNumber uint
	ActualWindowSize      uint
	ProposedWindowSize    uint
	SegmentTimer          *TransactionTimer
	RequestTimer          *TransactionTimer
	// transaction constants
	MaxSegmentsAccepted uint
	NumberOfApduRetries uint
	applicationEntity   *ApplicationEntity
	serviceLayer        ServiceHandler
	segments            []*Segment
	events              chan TransactionEvent
	// done is closed when the transaction ends, which stops its goroutine
	// and makes PushEvent drop further events.
	done     chan struct{}
	doneOnce sync.Once
}

// newTransaction returns the common part of a client or server transaction.
func newTransaction(id *TransactionID) Transaction {
	return Transaction{
		ID:     id,
		events: make(chan TransactionEvent, 16),
		done:   make(chan struct{}),
	}
}

func (t *Transaction) InWindow(seqA, seqB uint) bool {
	return ((seqA - seqB) % 256) < t.ActualWindowSize
}

// Start runs the transaction's events, one at a time, until the transaction
// ends.
func (t *Transaction) Start() {
	go func() {
		defer func() { logger.Trace("end of transaction ", t.ID.String()) }()
		for {
			// An event that ended the transaction is the last one run,
			// even if others are queued.
			select {
			case <-t.done:
				return
			default:
			}
			select {
			case e := <-t.events:
				e.Exec()
			case <-t.done:
				return
			}
		}
	}()
}

// PushEvent queues an event for the transaction. Events pushed after the
// transaction has ended are dropped.
func (t *Transaction) PushEvent(e TransactionEvent) {
	select {
	case t.events <- e:
	case <-t.done:
	}
}

// finish ends the transaction: its goroutine stops and its timers are
// stopped. It is called when the transaction is removed from the application
// entity, and can be called more than once.
func (t *Transaction) finish() {
	t.doneOnce.Do(func() {
		// Close done first: a timer callback blocked in PushEvent on a full
		// queue holds the timer lock that Stop needs.
		close(t.done)
		if t.RequestTimer != nil {
			t.RequestTimer.Stop()
		}
		if t.SegmentTimer != nil {
			t.SegmentTimer.Stop()
		}
	})
}
