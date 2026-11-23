package applicationlayer

import (
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/networklayer"
)

func TestNetworkRejectFailsPendingRequests(t *testing.T) {
	ae := NewApplicationEntity()
	ae.SetNetworkEntity(&secTestNet{})
	request := func(network bacnet.NetworkNumber) *ConfServFuture {
		dest := &bacnet.BACnetAddress{Network: network, Mac: &bacnet.AbstractMAC{0x01}}
		return ae.SendConfServRequest(bacnet.ConfirmedServiceChoiceReadProperty, dest, true,
			networklayer.NormalPriority, []byte{0x0c, 0x00, 0x00, 0x00, 0x01, 0x19, 0x55})
	}
	rejected1, rejected2 := request(777), request(777)
	other := request(5)

	report := &networklayer.NReportIndication{Reason: networklayer.RejectReasonNoRoute, Network: 777}
	ae.HandleNUnitReportIndication(report)

	for _, f := range []*ConfServFuture{rejected1, rejected2} {
		resp := f.WaitResponseWithTimeout(time.Second)
		if resp == nil {
			t.Fatal("request to the rejected network still pending")
		}
		if resp.Type != ResponseNetworkReject || resp.NetworkReject != report {
			t.Errorf("response %+v, want ResponseNetworkReject with the report", resp)
		}
	}
	if resp := other.WaitResponseWithTimeout(100 * time.Millisecond); resp != nil {
		t.Errorf("request to another network ended: %+v", resp)
	}
	ae.clientTransactionsMutex.Lock()
	pending := 0
	for _, tr := range ae.ClientTransactions {
		if tr != nil {
			pending++
		}
	}
	ae.clientTransactionsMutex.Unlock()
	if pending != 1 {
		t.Errorf("%d transactions left, want 1", pending)
	}
}
