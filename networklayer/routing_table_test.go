package networklayer

import (
	"bytes"
	"slices"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/linklayer"
)

func initializeRoutingTable(entries ...byte) *NPDU {
	n := NewNPDU().SetNetworkMessageType(InitializeRoutingTable)
	n.data = entries
	return n
}

// The Ack to a query lists the directly connected networks, then the
// learned routes; an update cannot change a directly connected network.
func TestRouterInitializeRoutingTableAck(t *testing.T) {
	a, b := newTestNet(t, 1, 10), newTestNet(t, 2, 20)
	r := newTestRouter(t, a, b)
	r.updateRoutingTable(500, &linklayer.VirtualMAC{0x07}, b.port)

	a.send(t, initializeRoutingTable(
		2,
		0x0B, 0xB8, 2, 1, 0x42, // DNET 3000 on port 2, port info 42
		0x00, 0x0A, 2, 0, // DNET 10 on port 2: directly connected on port 1
	))
	if ack := expectNetMsg(t, a.rx, InitializeRoutingTableAck); len(ack.data) != 0 {
		t.Errorf("update Ack carries % x, want nothing", ack.data)
	}
	if _, ok := r.lookupRoute(10); ok {
		t.Error("route learned to a directly connected network")
	}

	a.send(t, initializeRoutingTable(0))
	ack := expectNetMsg(t, a.rx, InitializeRoutingTableAck)
	want := []byte{
		4,
		0x00, 0x0A, 1, 0, // 10: port 1
		0x00, 0x14, 2, 1, 0x42, // 20: port 2, whose info was set
		0x01, 0xF4, 2, 1, 0x42, // 500 through port 2
		0x0B, 0xB8, 2, 1, 0x42, // 3000 through port 2
	}
	if !bytes.Equal(ack.data, want) {
		t.Errorf("Ack % x, want % x", ack.data, want)
	}
}

// The Ack to a request from behind another router is addressed to it with
// DNET/DADR, through the router it came from.
func TestRouterInitializeRoutingTableRemoteOriginator(t *testing.T) {
	a, b := newTestNet(t, 1, 10), newTestNet(t, 2, 20)
	newTestRouter(t, a, b)
	origin := &bacnet.BACnetAddress{Network: 99, Mac: &bacnet.AbstractMAC{0x42}}
	a.send(t, initializeRoutingTable(0).SetSource(origin))
	ack := expectNetMsg(t, a.rx, InitializeRoutingTableAck)
	if !ack.IsDestPresent() || ack.Destination.Network != 99 ||
		!bytes.Equal(ack.Destination.Mac.GetBytes(), []byte{0x42}) {
		t.Errorf("Ack addressed to %v, want 99:42", ack.Destination)
	}
}

// An I-Am-Router-To-Network that lists a directly connected network is a
// conflict: that network is neither learned nor relayed, the others are.
func TestRouterNetworkNumberConflict(t *testing.T) {
	a, b := newTestNet(t, 1, 10), newTestNet(t, 2, 20)
	r := newTestRouter(t, a, b)
	iam := NewNPDU().SetNetworkMessageType(IAmRouterToNetwork)
	iam.data = []byte{0x00, 0x14, 0x00, 0x1E} // 20 (connected to port 2), 30
	a.send(t, iam)
	relay := expectNetMsg(t, b.rx, IAmRouterToNetwork)
	if !bytes.Equal(relay.data, []byte{0x00, 0x1E}) {
		t.Errorf("relayed % x, want 00 1e", relay.data)
	}
	if entry, ok := r.lookupRoute(20); ok {
		t.Errorf("route to connected network 20 learned through port %d", entry.Port.ID)
	}
	if _, ok := r.lookupRoute(30); !ok {
		t.Error("route to network 30 not learned")
	}
}

// ProbeNetworks reports the networks another router announces: known
// routes at once, others when an I-Am-Router-To-Network answers its query.
func TestRouterProbeNetworks(t *testing.T) {
	a, b := newTestNet(t, 1, 10), newTestNet(t, 2, 20)
	r := newTestRouter(t, a, b)
	r.updateRoutingTable(500, &linklayer.VirtualMAC{0x07}, b.port)
	go func() {
		// A router on network 10 answers for 700, not for 800.
		timeout := time.After(time.Second)
		for {
			select {
			case q := <-a.rx:
				if q.NetworkMessageType == WhoIsRouterToNetwork && bytes.Equal(q.data, []byte{0x02, 0xBC}) {
					// version, control (network message), I-Am-Router-To-Network 700
					iam := []byte{0x01, 0x80, byte(IAmRouterToNetwork), 0x02, 0xBC}
					if err := a.station.Send(iam, []byte{routerMAC}); err != nil {
						t.Error(err)
					}
					return
				}
			case <-timeout:
				t.Error("no Who-Is-Router-To-Network 700")
				return
			}
		}
	}()
	start := time.Now()
	inUse := r.ProbeNetworks(300*time.Millisecond, 500, 700, 800)
	if !slices.Equal(inUse, []bacnet.NetworkNumber{500, 700}) {
		t.Errorf("in use %v, want [500 700]", inUse)
	}
	if d := time.Since(start); d < 300*time.Millisecond {
		t.Errorf("returned after %v, before the wait for 800", d)
	}
	if inUse := r.ProbeNetworks(time.Second, 500); len(inUse) != 1 {
		t.Errorf("known route: %v", inUse)
	}
}
