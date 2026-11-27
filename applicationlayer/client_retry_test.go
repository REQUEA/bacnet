package applicationlayer

import (
	"bytes"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/networklayer"
	"github.com/REQUEA/bacnet/objectmodel"
)

// timingSH is a service layer whose local device sets the client's timing.
type timingSH struct {
	secTestSH
}

func (h *timingSH) Device() *objectmodel.Device { return h.device }

const (
	testApduTimeout    = 100 * time.Millisecond
	testSegmentTimeout = 50 * time.Millisecond
	testRetries        = 2
)

// newRetryClient returns an application entity whose device has a short
// APDU_Timeout and APDU_Segment_Timeout, and 2 retries.
func newRetryClient(t *testing.T) (*ApplicationEntity, *secTestNet) {
	t.Helper()
	id := bacnet.BACnetObjectIdentifier(uint32(bacnet.BacnetDevice)<<22 | 1000)
	devObj := objectmodel.NewDeviceObject(
		id, "Client", bacnet.DeviceStatusOperational, "Vendor", 99, "Model", "1.0", "1.0",
		nil, nil, 480, bacnet.SegmentationSupportBoth,
		uint(testApduTimeout/time.Millisecond), testRetries, 0, 16,
	)
	if err := devObj.SetProperty(bacnet.ApduSegmentTimeout,
		objectmodel.NewUnsignedProperty(false, uint(testSegmentTimeout/time.Millisecond))); err != nil {
		t.Fatal(err)
	}
	net := &secTestNet{}
	ae := NewApplicationEntity()
	ae.SetNetworkEntity(net)
	ae.SetServiceLayer(&timingSH{secTestSH{device: objectmodel.NewDevice(devObj)}})
	return ae, net
}

// wantResent checks that the PDUs sent are copies of the first, count in all.
func wantResent(t *testing.T, sent [][]byte, count int) {
	t.Helper()
	if len(sent) != count {
		t.Fatalf("%d PDUs sent, want %d", len(sent), count)
	}
	for i, pdu := range sent[1:] {
		if !bytes.Equal(pdu, sent[0]) {
			t.Errorf("PDU %d % x differs from the first % x", i+2, pdu, sent[0])
		}
	}
}

// An unanswered request is sent again Number_Of_APDU_Retries times, with
// the same invoke ID, then fails.
func TestClientRetriesUnansweredRequest(t *testing.T) {
	ae, net := newRetryClient(t)
	dest := newSecTestAddr(9)
	start := time.Now()
	future := ae.SendConfServRequest(bacnet.ConfirmedServiceChoiceReadProperty, dest, true, 0, []byte{0x01})

	resp := future.WaitResponseWithTimeout(5 * time.Second)
	if resp == nil || resp.Type != ResponseTimeout {
		t.Fatalf("response %+v, want ResponseTimeout", resp)
	}
	if d := time.Since(start); d < (testRetries+1)*testApduTimeout {
		t.Errorf("failed after %v, before %d APDU timeouts", d, testRetries+1)
	}
	wantResent(t, net.getSent(), testRetries+1)
}

// An answer to a request sent again ends it.
func TestClientAnswerAfterRetry(t *testing.T) {
	ae, net := newRetryClient(t)
	dest := newSecTestAddr(9)
	future := ae.SendConfServRequest(bacnet.ConfirmedServiceChoiceWriteProperty, dest, true, 0, []byte{0x01})
	if !waitMinSent(net, 2, time.Second) {
		t.Fatal("request not sent again")
	}
	invokeID := net.getSent()[0][2]
	ae.HandleNUnitDataIndication(&networklayer.NPDUIndication{
		Source: dest, Dest: dest,
		Apdu: []byte{uint8(SimpleAck << 4), invokeID, byte(bacnet.ConfirmedServiceChoiceWriteProperty)},
	})
	if resp := future.WaitResponseWithTimeout(time.Second); resp == nil || resp.Type != ResponseConfirm {
		t.Fatalf("response %+v, want ResponseConfirm", resp)
	}
}

// A segment without SegmentAck is sent again Number_Of_APDU_Retries times,
// then the request fails.
func TestClientRetriesUnacknowledgedSegment(t *testing.T) {
	ae, net := newRetryClient(t)
	dest := newSecTestAddr(9)
	request := bytes.Repeat([]byte{0x55}, 600) // more than the 480 octets of the network
	future := ae.SendConfServRequest(bacnet.ConfirmedServiceChoiceWriteProperty, dest, true, 0, request)

	resp := future.WaitResponseWithTimeout(5 * time.Second)
	if resp == nil || resp.Type != ResponseTimeout {
		t.Fatalf("response %+v, want ResponseTimeout", resp)
	}
	wantResent(t, net.getSent(), testRetries+1)
}

// After the last SegmentAck of a segmented request, the request timer runs:
// with no answer, the request is sent again from its first segment.
func TestClientSegmentedRequestSentAgain(t *testing.T) {
	ae, net := newRetryClient(t)
	dest := newSecTestAddr(9)
	request := bytes.Repeat([]byte{0x55}, 600) // two segments
	future := ae.SendConfServRequest(bacnet.ConfirmedServiceChoiceWriteProperty, dest, true, 0, request)
	segmentAck := func(seq byte) {
		ae.HandleNUnitDataIndication(&networklayer.NPDUIndication{
			Source: dest, Dest: dest,
			Apdu: []byte{uint8(SegmentAck<<4) | 0x01, net.getSent()[0][2], seq, 1}, // from the server
		})
	}
	if !waitMinSent(net, 1, time.Second) {
		t.Fatal("first segment not sent")
	}
	segmentAck(0)
	if !waitMinSent(net, 2, time.Second) {
		t.Fatal("second segment not sent")
	}
	segmentAck(1) // the last one: the client now awaits the answer
	if !waitMinSent(net, 3, time.Second) {
		t.Fatal("request not sent again after the APDU timeout")
	}
	sent := net.getSent()
	if !bytes.Equal(sent[2], sent[0]) {
		t.Errorf("sent again % x..., want the first segment % x...", sent[2][:6], sent[0][:6])
	}
	if resp := future.WaitResponseWithTimeout(5 * time.Second); resp == nil || resp.Type != ResponseTimeout {
		t.Fatalf("response %+v, want ResponseTimeout", resp)
	}
}
