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
