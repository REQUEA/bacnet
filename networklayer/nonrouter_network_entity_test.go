package networklayer

import (
	"bytes"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/linklayer"
)

type npduCapture chan *NPDU

func (c npduCapture) HandleNPDU(_ bacnet.MAC, _ bacnet.MAC, buf []byte) error {
	npdu := &NPDU{}
	if err := npdu.UnmarshalBinary(buf); err != nil {
		return err
	}
	c <- npdu
	return nil
}

func (c npduCapture) expect(t *testing.T) *NPDU {
	t.Helper()
	select {
	case n := <-c:
		return n
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for NPDU")
		return nil
	}
}

func (c npduCapture) expectNone(t *testing.T) {
	t.Helper()
	select {
	case n := <-c:
		t.Fatalf("unexpected NPDU: %v", n)
	case <-time.After(50 * time.Millisecond):
	}
}

// newDefaultRouterFixture builds a non-router station (MAC 01) and two
// capturing stations standing in for routers (MACs FE and FD) on one
// virtual network.
func newDefaultRouterFixture(t *testing.T) (*NonRouterNetworkEntity, *Port, npduCapture, npduCapture) {
	t.Helper()
	vnet, err := linklayer.NewVirtualNetwork(linklayer.VirtualNetworkConfig{MACLength: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(vnet.Close)

	vp, _ := vnet.AddPort([]byte{0x01})
	port := NewPort(1, 1001, vp)
	ne := NewNonRouterNetworkEntity(port)
	port.SetNetworkEntity(ne)
	vp.SetNPDUHandler(port)
	vp.Start()

	captures := make([]npduCapture, 0, 2)
	for _, mac := range []byte{0xFE, 0xFD} {
		rp, _ := vnet.AddPort([]byte{mac})
		c := make(npduCapture, 4)
		rp.SetNPDUHandler(c)
		rp.Start()
		captures = append(captures, c)
	}
	return ne, port, captures[0], captures[1]
}

func remoteDest() *bacnet.BACnetAddress {
	return &bacnet.BACnetAddress{Network: 10, Mac: &bacnet.AbstractMAC{0x0A, 0x0B}}
}

func TestNonRouterWithoutDefaultRouterSendsWhoIsRouter(t *testing.T) {
	ne, _, routerA, routerB := newDefaultRouterFixture(t)

	if err := ne.NUnitDataRequest(remoteDest(), false, NormalPriority, []byte{0x10, 0x08}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []npduCapture{routerA, routerB} {
		n := c.expect(t)
		if !n.IsNetworkMessage() || n.NetworkMessageType != WhoIsRouterToNetwork {
			t.Errorf("got %v, want Who-Is-Router-To-Network", n)
		}
	}
}

func TestNonRouterDefaultRouter(t *testing.T) {
	ne, _, routerA, routerB := newDefaultRouterFixture(t)
	ne.SetDefaultRouter(&linklayer.VirtualMAC{0xFE})
	if !bytes.Equal(ne.DefaultRouter().GetBytes(), []byte{0xFE}) {
		t.Fatalf("DefaultRouter() = %v", ne.DefaultRouter())
	}

	apdu := []byte{0x10, 0x08}
	if err := ne.NUnitDataRequest(remoteDest(), true, UrgentPriority, apdu); err != nil {
		t.Fatal(err)
	}
	n := routerA.expect(t)
	if n.IsNetworkMessage() {
		t.Fatalf("got network message %v, want the application NPDU", n)
	}
	if !n.IsDestPresent() || n.Destination.Network != 10 ||
		!bytes.Equal(n.Destination.Mac.GetBytes(), []byte{0x0A, 0x0B}) {
		t.Errorf("destination = %v, want 10/0a0b", n.Destination)
	}
	if !n.IsExpectingReply() || n.GetPriority() != UrgentPriority {
		t.Errorf("control = %08b, want DER and urgent priority", n.Control)
	}
	if !bytes.Equal(n.data, apdu) {
		t.Errorf("APDU = %x, want %x", n.data, apdu)
	}
	routerB.expectNone(t)

	// Removing the default router restores the Who-Is-Router behaviour.
	ne.SetDefaultRouter(nil)
	if err := ne.NUnitDataRequest(remoteDest(), false, NormalPriority, apdu); err != nil {
		t.Fatal(err)
	}
	if n := routerA.expect(t); n.NetworkMessageType != WhoIsRouterToNetwork {
		t.Errorf("got %v, want Who-Is-Router-To-Network", n)
	}
}

func TestNonRouterLearnedRouteOverridesDefaultRouter(t *testing.T) {
	ne, port, routerA, routerB := newDefaultRouterFixture(t)
	ne.SetDefaultRouter(&linklayer.VirtualMAC{0xFE})
	ne.updateRoutingTable(10, &linklayer.VirtualMAC{0xFD}, port)

	if err := ne.NUnitDataRequest(remoteDest(), false, NormalPriority, []byte{0x10, 0x08}); err != nil {
		t.Fatal(err)
	}
	if n := routerB.expect(t); n.Destination == nil || n.Destination.Network != 10 {
		t.Errorf("learned router got %v, want NPDU for network 10", n)
	}
	routerA.expectNone(t)

	// Networks without a learned route still use the default router.
	other := &bacnet.BACnetAddress{Network: 20, Mac: &bacnet.AbstractMAC{0x01}}
	if err := ne.NUnitDataRequest(other, false, NormalPriority, []byte{0x10, 0x08}); err != nil {
		t.Fatal(err)
	}
	if n := routerA.expect(t); n.Destination == nil || n.Destination.Network != 20 {
		t.Errorf("default router got %v, want NPDU for network 20", n)
	}
	routerB.expectNone(t)
}

// newNetworkNumberFixture builds a non-router station (MAC 01) and a station
// (MAC FE) that sends to it and captures what it broadcasts.
func newNetworkNumberFixture(t *testing.T) (*NonRouterNetworkEntity, *linklayer.VirtualPort, npduCapture) {
	t.Helper()
	vnet, err := linklayer.NewVirtualNetwork(linklayer.VirtualNetworkConfig{MACLength: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(vnet.Close)
	vp, _ := vnet.AddPort([]byte{0x01})
	port := NewPort(1, 0, vp)
	ne := NewNonRouterNetworkEntity(port)
	port.SetNetworkEntity(ne)
	vp.SetNPDUHandler(port)
	vp.Start()

	station, _ := vnet.AddPort([]byte{0xFE})
	c := make(npduCapture, 8)
	station.SetNPDUHandler(c)
	station.Start()
	return ne, station, c
}

func sendFrom(t *testing.T, station *linklayer.VirtualPort, npdu *NPDU) {
	t.Helper()
	b, err := npdu.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	if err := station.Send(b, []byte{0x01}); err != nil {
		t.Fatal(err)
	}
}

func TestNonRouterNetworkNumber(t *testing.T) {
	ne, station, rx := newNetworkNumberFixture(t)
	whatIs := func() *NPDU { return NewNPDU().SetNetworkMessageType(WhatIsNetworkNumber) }

	t.Run("unknown: no answer", func(t *testing.T) {
		if n, q := ne.NetworkNumber(); n != 0 || q != bacnet.NetworkNumberUnknown {
			t.Fatalf("initial network number %d, quality %d", n, q)
		}
		sendFrom(t, station, whatIs())
		rx.expectNone(t)
	})
	t.Run("learned from Network-Number-Is", func(t *testing.T) {
		sendFrom(t, station, NewNetworkNumberIsNPDU(7, true))
		deadline := time.Now().Add(time.Second)
		for {
			if n, q := ne.NetworkNumber(); n == 7 && q == bacnet.NetworkNumberLearned {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("network number 7 not learned")
			}
			time.Sleep(5 * time.Millisecond)
		}
		sendFrom(t, station, whatIs())
		if is := rx.expect(t); is.NetworkMessageType != NetworkNumberIs || !bytes.Equal(is.data, []byte{0x00, 0x07, 0x00}) {
			t.Errorf("answer %v with % x, want Network-Number-Is 00 07 00 (learned)", is.NetworkMessageType, is.data)
		}
	})
	t.Run("routed messages are ignored", func(t *testing.T) {
		sendFrom(t, station, whatIs().SetSource(&bacnet.BACnetAddress{Network: 5, Mac: &linklayer.VirtualMAC{9}}))
		sendFrom(t, station, whatIs().SetDest(&bacnet.BACnetAddress{Network: bacnet.BroadcastDNET}))
		sendFrom(t, station, NewNetworkNumberIsNPDU(8, true).SetSource(&bacnet.BACnetAddress{Network: 5, Mac: &linklayer.VirtualMAC{9}}))
		rx.expectNone(t)
		if n, _ := ne.NetworkNumber(); n != 7 {
			t.Errorf("network number changed to %d by a routed Network-Number-Is", n)
		}
	})
	t.Run("configured", func(t *testing.T) {
		ne.SetNetworkNumber(1001)
		sendFrom(t, station, NewNetworkNumberIsNPDU(9, true))
		sendFrom(t, station, whatIs())
		if is := rx.expect(t); !bytes.Equal(is.data, []byte{0x03, 0xe9, 0x01}) {
			t.Errorf("answer % x, want 03 e9 01 (configured)", is.data)
		}
		if n, q := ne.NetworkNumber(); n != 1001 || q != bacnet.NetworkNumberConfigured {
			t.Errorf("configured number replaced: %d, quality %d", n, q)
		}
	})
}

type reportRecorder chan *NReportIndication

func (r reportRecorder) HandleNUnitDataIndication(*NPDUIndication)        {}
func (r reportRecorder) HandleNUnitReportIndication(i *NReportIndication) { r <- i }

func TestNonRouterReportsReject(t *testing.T) {
	ne, station, _ := newNetworkNumberFixture(t)
	reports := make(reportRecorder, 4)
	ne.SetAPDUHandler(reports)

	sendFrom(t, station, NewRejectMessageToNetworkNPDU(RejectReasonRouterBusy, 777))
	select {
	case r := <-reports:
		if r.Reason != RejectReasonRouterBusy || r.Network != 777 {
			t.Errorf("report: reason %d, network %d", r.Reason, r.Network)
		}
		if r.Source == nil || !bytes.Equal(r.Source.Mac.GetBytes(), []byte{0xFE}) {
			t.Errorf("report source %v, want the router FE", r.Source)
		}
	case <-time.After(time.Second):
		t.Fatal("no report for Reject-Message-To-Network")
	}
}
