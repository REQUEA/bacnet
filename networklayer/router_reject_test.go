package networklayer

import (
	"bytes"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/linklayer"
)

// newConfiguredTestNet is newTestNet with a virtual network configuration,
// and the station's NPDU handler h.
func newConfiguredTestNet(t *testing.T, id, dnet int, cfg linklayer.VirtualNetworkConfig, h linklayer.NPDUHandler) *testNet {
	t.Helper()
	cfg.MACLength = 1
	vnet, err := linklayer.NewVirtualNetwork(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(vnet.Close)
	vp, _ := vnet.AddPort([]byte{routerMAC})
	port := NewPort(id, dnet, vp)
	vp.SetNPDUHandler(port)
	vp.Start()
	station, _ := vnet.AddPort([]byte{0x01})
	station.SetNPDUHandler(h)
	station.Start()
	return &testNet{vnet: vnet, port: port, station: station}
}

// expectReject waits for a Reject-Message-To-Network and checks it.
func expectReject(t *testing.T, c npduCapture, reason RejectReason, dnet bacnet.NetworkNumber) {
	t.Helper()
	n := expectNetMsg(t, c, RejectMessageToNetwork)
	r, d, err := parseRejectMessageToNetwork(n)
	if err != nil || r != reason || d != dnet {
		t.Errorf("reject %v for network %d (%v), want %v for %d", r, d, err, reason, dnet)
	}
}

// expectNetworks waits for a network message of type typ and checks the
// networks it lists.
func expectNetworks(t *testing.T, c npduCapture, typ NetworkMessageType, dnets ...uint16) {
	t.Helper()
	n := expectNetMsg(t, c, typ)
	want := make([]byte, 0, 2*len(dnets))
	for _, d := range dnets {
		want = append(want, byte(d>>8), byte(d))
	}
	if !bytes.Equal(n.data, want) {
		t.Errorf("%v lists % x, want % x", typ, n.data, want)
	}
}

func startRouter(t *testing.T, nets ...*testNet) *RouterNetworkEntity {
	t.Helper()
	r := newTestRouter(t, nets...)
	r.Start()
	for _, n := range nets {
		if n.rx != nil {
			expectNetMsg(t, n.rx, IAmRouterToNetwork)
		}
	}
	return r
}

func routedAPDU(dnet bacnet.NetworkNumber, size int) *NPDU {
	n := NewNPDU().SetDest(&bacnet.BACnetAddress{Network: dnet, Mac: &bacnet.AbstractMAC{0x01}})
	n.data = make([]byte, size)
	return n
}

// A network message of a type the router does not implement, sent to it, is
// rejected with reason 3; a global broadcast one is only forwarded.
func TestRouterRejectsUnknownMessageType(t *testing.T) {
	a := newTestNet(t, 1, 1001)
	b := newTestNet(t, 2, 1002)
	startRouter(t, a, b)

	for _, typ := range []NetworkMessageType{0x7F, 0x80, EstablishConnectionToNetwork, SecurityPayload} {
		a.send(t, NewNPDU().SetNetworkMessageType(typ))
		expectReject(t, a.rx, RejectReasonUnknownMessageType, 0)
	}

	a.send(t, NewNPDU().SetNetworkMessageType(0x7F).SetDest(&bacnet.BACnetAddress{Network: bacnet.BroadcastDNET}))
	expectNetMsg(t, b.rx, 0x7F)
	a.rx.expectNone(t)
}

// An NPDU longer than the next network carries is rejected with reason 4.
func TestRouterRejectsMessageTooLong(t *testing.T) {
	a := newTestNet(t, 1, 1001)
	brx := make(npduCapture, 32)
	b := newConfiguredTestNet(t, 2, 1002, linklayer.VirtualNetworkConfig{MaxPDULength: 50}, brx)
	b.rx = brx
	startRouter(t, a, b)

	a.send(t, routedAPDU(1002, 51))
	expectReject(t, a.rx, RejectReasonMessageTooLong, 1002)
	b.rx.expectNone(t)

	a.send(t, routedAPDU(1002, 50))
	if n := b.rx.expect(t); len(n.data) != 50 {
		t.Errorf("forwarded %d octets, want 50", len(n.data))
	}
}

// blockingHandler blocks every NPDU until released.
type blockingHandler chan struct{}

func (h blockingHandler) HandleNPDU(bacnet.MAC, bacnet.MAC, []byte) error {
	<-h
	return nil
}

// When the next network's datalink is congested, the NPDU is rejected with
// reason 2, and the router announces it is busy for that network, then
// available once the congestion is over.
func TestRouterBusyOnCongestion(t *testing.T) {
	a := newTestNet(t, 1, 1001)
	release := make(blockingHandler)
	b := newConfiguredTestNet(t, 2, 1002, linklayer.VirtualNetworkConfig{QueueLength: 1}, release)
	r := startRouter(t, a, b)
	r.SetBusyHold(100 * time.Millisecond)

	// The station takes the first NPDU and blocks, the second fills the
	// queue, the third does not fit.
	for range 3 {
		a.send(t, routedAPDU(1002, 1))
	}
	expectReject(t, a.rx, RejectReasonRouterBusy, 1002)
	expectNetworks(t, a.rx, RouterBusyToNewtork, 1002)
	close(release)
	expectNetworks(t, a.rx, RouterAvailableToNetwork, 1002)
}
