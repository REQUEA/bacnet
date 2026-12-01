package applicationlayer

import (
	"errors"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/networklayer"
	"github.com/REQUEA/bacnet/objectmodel"
)

// slowSH answers every confirmed request with a SimpleAck after delay, on the
// transaction's goroutine like the real service layer.
type slowSH struct {
	secTestSH
	ae      *ApplicationEntity
	delay   time.Duration
	replied chan error
	aborted chan uint8
}

func (h *slowSH) HandleConfServIndication(ind *APDUIndication, choice bacnet.BACnetConfirmedServiceChoice) {
	time.Sleep(h.delay)
	h.replied <- h.ae.SendConfServResponse(ind.InvokeID, ind.Source, choice, nil)
}

func (h *slowSH) HandleAbortIndication(_ *APDUIndication, _ bacnet.BACnetConfirmedServiceChoice, reason uint8) {
	h.aborted <- reason
}

// newSlowServer returns an application entity whose device has an APDU
// timeout of 100 ms, and whose service replies after delay.
func newSlowServer(delay time.Duration) (*ApplicationEntity, *secTestNet, *slowSH) {
	net := &secTestNet{}
	ae := NewApplicationEntity()
	ae.SetNetworkEntity(net)
	dev := objectmodel.NewDevice(objectmodel.NewDeviceObject(
		bacnet.BACnetObjectIdentifier(uint32(bacnet.BacnetDevice)<<22|1000), "Slow",
		bacnet.DeviceStatusOperational, "Vendor", 99, "Model", "1.0", "1.0",
		nil, nil, 480, bacnet.SegmentationSupportBoth, 100, 3, 0, 16,
	))
	sh := &slowSH{secTestSH: secTestSH{device: dev}, ae: ae, delay: delay,
		replied: make(chan error, 1), aborted: make(chan uint8, 1)}
	ae.SetServiceLayer(sh)
	return ae, net, sh
}

func sendConfirmedRequest(ae *ApplicationEntity) {
	ae.HandleNUnitDataIndication(&networklayer.NPDUIndication{
		Source: newSecTestAddr(1, 2, 3, 4),
		Dest:   newSecTestAddr(5, 6, 7, 8),
		// unsegmented request, invoke ID 7, WriteProperty
		Apdu: []byte{0x00, 0x05, 7, byte(bacnet.ConfirmedServiceChoiceWriteProperty), 0xAA},
	})
}

func pduTypes(n *secTestNet) []PDUType {
	sent := n.getSent()
	types := make([]PDUType, 0, len(sent))
	for _, pdu := range sent {
		types = append(types, PDUType(pdu[0]>>4))
	}
	return types
}

func serverTransactions(ae *ApplicationEntity) int {
	ae.serverTransactionsMutex.Lock()
	defer ae.serverTransactionsMutex.Unlock()
	n := 0
	for _, t := range ae.ServerTransactions {
		if t != nil {
			n++
		}
	}
	return n
}

// A service slower than APDU_Timeout: the client gets an Abort while the
// service still runs, and the late reply is not sent.
func TestServerReplyTimeout(t *testing.T) {
	ae, net, sh := newSlowServer(300 * time.Millisecond)
	sendConfirmedRequest(ae)

	abort := findAbortPDU(net, true, time.Second)
	if abort == nil {
		t.Fatal("no Abort after APDU_Timeout")
	}
	if abort[1] != 7 || abort[2] != uint8(bacnet.AbortReasonApplicationExceededReplyTime) {
		t.Errorf("Abort % x, want invoke ID 7 and reason application-exceeded-reply-time", abort)
	}
	select {
	case reason := <-sh.aborted:
		if reason != uint8(bacnet.AbortReasonApplicationExceededReplyTime) {
			t.Errorf("abort indication reason %d", reason)
		}
	case <-time.After(time.Second):
		t.Error("service layer not told about the abort")
	}
	if err := <-sh.replied; !errors.Is(err, ErrReplyTimedOut) {
		t.Errorf("late reply: got %v, want ErrReplyTimedOut", err)
	}
	if got := pduTypes(net); len(got) != 1 || got[0] != Abort {
		t.Errorf("PDUs sent %v, want only the Abort", got)
	}
	if n := serverTransactions(ae); n != 0 {
		t.Errorf("%d server transactions left", n)
	}
}

// A service that replies in time: no Abort, even after the timeout elapses.
func TestServerReplyInTime(t *testing.T) {
	ae, net, sh := newSlowServer(10 * time.Millisecond)
	sendConfirmedRequest(ae)
	if err := <-sh.replied; err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) // past APDU_Timeout
	if got := pduTypes(net); len(got) != 1 || got[0] != SimpleAck {
		t.Errorf("PDUs sent %v, want only the SimpleAck", got)
	}
	select {
	case <-sh.aborted:
		t.Error("abort indication after a reply in time")
	default:
	}
	if n := serverTransactions(ae); n != 0 {
		t.Errorf("%d server transactions left", n)
	}
}

// The server aborts a little before APDU_Timeout, so that the Abort reaches
// a client with the same timeout before it sends the request again.
func TestServerReplyTimeoutMargin(t *testing.T) {
	for _, tc := range []struct{ apdu, want time.Duration }{
		{100 * time.Millisecond, 90 * time.Millisecond},
		{3 * time.Second, 2700 * time.Millisecond},
		{10 * time.Second, 9500 * time.Millisecond},
		{60 * time.Second, 59500 * time.Millisecond},
	} {
		if got := serverReplyTimeout(tc.apdu); got != tc.want {
			t.Errorf("APDU_Timeout %v: abort after %v, want %v", tc.apdu, got, tc.want)
		}
	}
}
