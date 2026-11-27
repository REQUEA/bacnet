package networklayer

import (
	"errors"
	"testing"

	"github.com/REQUEA/bacnet"
)

// An empty NPDU is an error for both kinds of network entity, not a panic.
func TestEmptyNPDU(t *testing.T) {
	n := newTestNet(t, 1, 1001)
	newTestRouter(t, n)
	if err := n.port.HandleNPDU(nil, &bacnet.AbstractMAC{0x01}, nil); err == nil || errors.Is(err, ErrPanic) {
		t.Errorf("router: %v, want a decoding error", err)
	}

	_, port, _, _ := newDefaultRouterFixture(t)
	if err := port.HandleNPDU(nil, &bacnet.AbstractMAC{0xFE}, []byte{}); err == nil || errors.Is(err, ErrPanic) {
		t.Errorf("non-router: %v, want a decoding error", err)
	}
}

type panickingEntity struct{ NetworkEntity }

func (panickingEntity) NUnitDataIndication(*Port, bacnet.MAC, bacnet.MAC, []byte) error {
	panic("bug")
}

// A panic while handling a received NPDU is returned as ErrPanic.
func TestHandleNPDURecoversPanic(t *testing.T) {
	p := NewPort(1, 1, nil)
	p.SetNetworkEntity(panickingEntity{})
	if err := p.HandleNPDU(nil, nil, []byte{0x01, 0x00}); !errors.Is(err, ErrPanic) {
		t.Errorf("err = %v, want ErrPanic", err)
	}
}

// A remote broadcast to a directly connected network is broadcast on it.
func TestRouterRemoteBroadcastToDirectNetwork(t *testing.T) {
	a := newTestNet(t, 1, 1001)
	b := newTestNet(t, 2, 1002)
	r := newTestRouter(t, a, b)
	r.Start()
	expectNetMsg(t, a.rx, IAmRouterToNetwork)
	expectNetMsg(t, b.rx, IAmRouterToNetwork)

	// From the local application: no MAC at all.
	if err := r.NUnitDataRequest(&bacnet.BACnetAddress{Network: 1002}, false, 0, []byte{0x10, 0x08}); err != nil {
		t.Fatal(err)
	}
	if n := b.rx.expect(t); n.IsNetworkMessage() || n.IsDestPresent() {
		t.Errorf("got %v, want the APDU without DNET", n)
	}

	// Received from network 1001 with DLEN 0.
	a.send(t, NewNPDU().SetDest(&bacnet.BACnetAddress{Network: 1002, Mac: &bacnet.AbstractMAC{}}))
	if n := b.rx.expect(t); n.IsNetworkMessage() || n.IsDestPresent() || !n.IsSourcePresent() {
		t.Errorf("got %v, want the APDU with SNET and without DNET", n)
	}
}

// A routed NPDU is forwarded with its hop count decremented, and discarded
// when it arrives with a hop count of 0 or reaches 0.
func TestRouterHopCount(t *testing.T) {
	a := newTestNet(t, 1, 1001)
	b := newTestNet(t, 2, 1002)
	r := newTestRouter(t, a, b)
	r.Start()
	expectNetMsg(t, a.rx, IAmRouterToNetwork)
	expectNetMsg(t, b.rx, IAmRouterToNetwork)

	broadcast := func(hops byte) *NPDU {
		n := NewNPDU().SetDest(&bacnet.BACnetAddress{Network: bacnet.BroadcastDNET})
		n.HopCount = hops
		return n
	}
	a.send(t, broadcast(0))
	a.send(t, broadcast(1))
	b.rx.expectNone(t)

	a.send(t, broadcast(2))
	if n := b.rx.expect(t); n.HopCount != 1 {
		t.Errorf("hop count %d, want 1", n.HopCount)
	}
}
