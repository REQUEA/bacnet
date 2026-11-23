package networklayer

import (
	"bytes"
	"encoding/binary"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/linklayer"
)

const routerMAC = 0xFE

// testNet is a virtual network with one router port (MAC FE) and one
// capturing station (MAC 01).
type testNet struct {
	vnet    *linklayer.VirtualNetwork
	port    *Port // router side
	station *linklayer.VirtualPort
	rx      npduCapture
}

func newTestNet(t *testing.T, id int, dnet int) *testNet {
	t.Helper()
	vnet, err := linklayer.NewVirtualNetwork(linklayer.VirtualNetworkConfig{MACLength: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(vnet.Close)
	vp, _ := vnet.AddPort([]byte{routerMAC})
	port := NewPort(id, dnet, vp)
	vp.SetNPDUHandler(port)
	vp.Start()

	station, _ := vnet.AddPort([]byte{0x01})
	rx := make(npduCapture, 32)
	station.SetNPDUHandler(rx)
	station.Start()
	return &testNet{vnet: vnet, port: port, station: station, rx: rx}
}

// send transmits npdu from the station to the router.
func (n *testNet) send(t *testing.T, npdu *NPDU) {
	t.Helper()
	b, err := npdu.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	if err := n.station.Send(b, []byte{routerMAC}); err != nil {
		t.Fatal(err)
	}
}

func newTestRouter(t *testing.T, nets ...*testNet) *RouterNetworkEntity {
	t.Helper()
	r := NewRouterNetworkEntity()
	for _, n := range nets {
		n.port.SetNetworkEntity(r)
		if err := r.AddPort(n.port); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

// expectNetMsg waits for a network message of type typ, skipping others.
func expectNetMsg(t *testing.T, c npduCapture, typ NetworkMessageType) *NPDU {
	t.Helper()
	deadline := time.After(time.Second)
	for {
		select {
		case n := <-c:
			if n.IsNetworkMessage() && n.NetworkMessageType == typ {
				return n
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %v", typ)
			return nil
		}
	}
}

// expectNoNetMsg fails if a network message of type typ arrives.
func expectNoNetMsg(t *testing.T, c npduCapture, typ NetworkMessageType) {
	t.Helper()
	deadline := time.After(100 * time.Millisecond)
	for {
		select {
		case n := <-c:
			if n.IsNetworkMessage() && n.NetworkMessageType == typ {
				t.Fatalf("unexpected %v: %v", typ, n)
			}
		case <-deadline:
			return
		}
	}
}

func drain(c npduCapture) {
	for {
		select {
		case <-c:
		case <-time.After(50 * time.Millisecond):
			return
		}
	}
}

func networksIn(n *NPDU) []bacnet.NetworkNumber {
	var dnets []bacnet.NetworkNumber
	for i := 0; i+1 < len(n.data); i += 2 {
		dnets = append(dnets, bacnet.NetworkNumber(binary.BigEndian.Uint16(n.data[i:])))
	}
	slices.Sort(dnets)
	return dnets
}

func TestRouterAddPortValidation(t *testing.T) {
	a := newTestNet(t, 1, 10)
	r := newTestRouter(t, a)

	if err := r.AddPort(NewPort(0, 30, nil)); !errors.Is(err, ErrInvalidPortID) {
		t.Errorf("port ID 0: got %v", err)
	}
	if err := r.AddPort(NewPort(1, 30, nil)); !errors.Is(err, ErrDuplicatePortID) {
		t.Errorf("duplicate port ID: got %v", err)
	}
	if err := r.AddPort(NewPort(2, 10, nil)); !errors.Is(err, ErrDuplicateDNET) {
		t.Errorf("duplicate DNET: got %v", err)
	}
	if len(r.Ports()) != 1 {
		t.Errorf("rejected ports were added: %d ports", len(r.Ports()))
	}
}

func TestRouterStartAnnouncesNetworks(t *testing.T) {
	a, b, c := newTestNet(t, 1, 10), newTestNet(t, 2, 20), newTestNet(t, 3, 30)
	r := newTestRouter(t, a, b, c)
	r.Start()
	r.Start() // idempotent

	for _, tc := range []struct {
		net  *testNet
		want []bacnet.NetworkNumber
	}{{a, []bacnet.NetworkNumber{20, 30}}, {b, []bacnet.NetworkNumber{10, 30}}, {c, []bacnet.NetworkNumber{10, 20}}} {
		n := expectNetMsg(t, tc.net.rx, IAmRouterToNetwork)
		if got := networksIn(n); !slices.Equal(got, tc.want) {
			t.Errorf("port %d announced %v, want %v", tc.net.port.ID, got, tc.want)
		}
		expectNoNetMsg(t, tc.net.rx, IAmRouterToNetwork) // only one announcement
	}
}

func TestRouterAddPortAfterStart(t *testing.T) {
	a, b := newTestNet(t, 1, 10), newTestNet(t, 2, 20)
	r := newTestRouter(t, a, b)
	r.updateRoutingTable(500, &linklayer.VirtualMAC{0x07}, a.port) // learned route behind a
	r.updateRoutingTable(1001, &linklayer.VirtualMAC{0x07}, a.port)
	r.Start()
	drain(a.rx)
	drain(b.rx)

	v := newTestNet(t, 3, 1001)
	v.port.SetNetworkEntity(r)
	if err := r.AddPort(v.port); err != nil {
		t.Fatal(err)
	}

	for _, existing := range []*testNet{a, b} {
		n := expectNetMsg(t, existing.rx, IAmRouterToNetwork)
		if got := networksIn(n); !slices.Equal(got, []bacnet.NetworkNumber{1001}) {
			t.Errorf("port %d: new network announced as %v, want [1001]", existing.port.ID, got)
		}
	}
	n := expectNetMsg(t, v.rx, IAmRouterToNetwork)
	if got, want := networksIn(n), []bacnet.NetworkNumber{10, 20, 500}; !slices.Equal(got, want) {
		t.Errorf("new port announced %v, want %v", got, want)
	}
	if _, ok := r.lookupRoute(1001); ok {
		t.Error("learned route to the newly connected network was kept")
	}

	// Traffic for the new network is delivered on it.
	npdu := NewNPDU().SetDest(&bacnet.BACnetAddress{Network: 1001, Mac: &bacnet.AbstractMAC{0x01}})
	npdu.data = []byte{0x10, 0x08}
	a.send(t, npdu)
	select {
	case got := <-v.rx:
		if got.IsDestPresent() || !bytes.Equal(got.data, npdu.data) {
			t.Errorf("delivered NPDU = %v / %x", got, got.data)
		}
		if got.Source == nil || got.Source.Network != 10 {
			t.Errorf("SNET = %v, want 10", got.Source)
		}
	case <-time.After(time.Second):
		t.Fatal("NPDU for new network not delivered")
	}
}

func TestRouterRemovePort(t *testing.T) {
	a, b, c := newTestNet(t, 1, 10), newTestNet(t, 2, 20), newTestNet(t, 3, 30)
	r := newTestRouter(t, a, b, c)
	r.updateRoutingTable(500, &linklayer.VirtualMAC{0x07}, c.port)
	r.updateRoutingTable(600, &linklayer.VirtualMAC{0x07}, a.port)

	if err := r.RemovePort(9); !errors.Is(err, ErrUnknownPort) {
		t.Errorf("unknown port: got %v", err)
	}
	if err := r.RemovePort(3); err != nil {
		t.Fatal(err)
	}
	if len(r.Ports()) != 2 {
		t.Errorf("%d ports left, want 2", len(r.Ports()))
	}
	if _, ok := r.lookupRoute(500); ok {
		t.Error("route through removed port kept")
	}
	if _, ok := r.lookupRoute(600); !ok {
		t.Error("route through another port removed")
	}

	r.Start()
	drain(a.rx)
	drain(c.rx)
	// Network 30 is no longer reachable: traffic for it turns into a
	// Who-Is-Router-To-Network and never reaches the removed port.
	npdu := NewNPDU().SetDest(&bacnet.BACnetAddress{Network: 30, Mac: &bacnet.AbstractMAC{0x01}})
	npdu.data = []byte{0x10, 0x08}
	a.send(t, npdu)
	expectNetMsg(t, b.rx, WhoIsRouterToNetwork)
	select {
	case got := <-c.rx:
		t.Fatalf("removed port received %v", got)
	case <-time.After(100 * time.Millisecond):
	}

	// The ID and network number can be reused.
	c2 := newTestNet(t, 3, 30)
	c2.port.SetNetworkEntity(r)
	if err := r.AddPort(c2.port); err != nil {
		t.Errorf("re-adding port: %v", err)
	}
}

func TestRouterWhoIsRouterToNetwork(t *testing.T) {
	a, b := newTestNet(t, 1, 10), newTestNet(t, 2, 20)
	r := newTestRouter(t, a, b)
	r.updateRoutingTable(500, &linklayer.VirtualMAC{0x07}, b.port)
	r.updateRoutingTable(600, &linklayer.VirtualMAC{0x07}, a.port)
	r.Start()
	drain(a.rx)
	drain(b.rx)

	t.Run("directly connected other network", func(t *testing.T) {
		a.send(t, NewWhoIsRouterToNetworkNPDU(20))
		if got := networksIn(expectNetMsg(t, a.rx, IAmRouterToNetwork)); !slices.Equal(got, []bacnet.NetworkNumber{20}) {
			t.Errorf("answered %v, want [20]", got)
		}
	})
	t.Run("learned route through other port", func(t *testing.T) {
		a.send(t, NewWhoIsRouterToNetworkNPDU(500))
		if got := networksIn(expectNetMsg(t, a.rx, IAmRouterToNetwork)); !slices.Equal(got, []bacnet.NetworkNumber{500}) {
			t.Errorf("answered %v, want [500]", got)
		}
	})
	t.Run("requester's own network", func(t *testing.T) {
		a.send(t, NewWhoIsRouterToNetworkNPDU(10))
		expectNoNetMsg(t, a.rx, IAmRouterToNetwork)
	})
	t.Run("route through requester's port", func(t *testing.T) {
		a.send(t, NewWhoIsRouterToNetworkNPDU(600))
		expectNoNetMsg(t, a.rx, IAmRouterToNetwork)
	})
	t.Run("no network", func(t *testing.T) {
		a.send(t, NewNPDU().SetNetworkMessageType(WhoIsRouterToNetwork))
		if got := networksIn(expectNetMsg(t, a.rx, IAmRouterToNetwork)); !slices.Equal(got, []bacnet.NetworkNumber{20, 500}) {
			t.Errorf("answered %v, want [20 500]", got)
		}
	})
	t.Run("unknown network is forwarded", func(t *testing.T) {
		a.send(t, NewWhoIsRouterToNetworkNPDU(777))
		n := expectNetMsg(t, b.rx, WhoIsRouterToNetwork)
		if got := networksIn(n); !slices.Equal(got, []bacnet.NetworkNumber{777}) {
			t.Errorf("forwarded query for %v, want [777]", got)
		}
		if n.Source == nil || n.Source.Network != 10 || !bytes.Equal(n.Source.Mac.GetBytes(), []byte{0x01}) {
			t.Errorf("forwarded SNET/SADR = %v, want 10/01", n.Source)
		}
		expectNoNetMsg(t, a.rx, WhoIsRouterToNetwork) // not sent back on the source port
	})
}

func TestRouterInitializeRoutingTable(t *testing.T) {
	a, b := newTestNet(t, 1, 10), newTestNet(t, 2, 20)
	r := newTestRouter(t, a, b)

	irt := NewNPDU().SetNetworkMessageType(InitializeRoutingTable)
	irt.data = []byte{
		1,          // number of ports
		0x0B, 0xB8, // DNET 3000
		2, // port ID
		0, // port info length
	}
	a.send(t, irt)
	expectNetMsg(t, a.rx, InitializeRoutingTableAck)

	entry, ok := r.lookupRoute(3000)
	if !ok {
		t.Fatal("no route to network 3000 after Initialize-Routing-Table")
	}
	if entry.Port != b.port {
		t.Errorf("route to 3000 uses port %d, want 2", entry.Port.ID)
	}
}

// Ports are added and removed while traffic is routed; run with -race.
func TestRouterConcurrentPortChanges(t *testing.T) {
	a, b := newTestNet(t, 1, 10), newTestNet(t, 2, 20)
	r := newTestRouter(t, a, b)
	r.Start()

	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		npdu := NewNPDU().SetDest(&bacnet.BACnetAddress{Network: 20, Mac: &bacnet.AbstractMAC{0x01}})
		npdu.data = []byte{0x10, 0x08}
		b, _ := npdu.MarshalBinary()
		for {
			select {
			case <-stop:
				return
			default:
				_ = a.station.Send(b, []byte{routerMAC})
				_ = r.NUnitDataRequest(&bacnet.BACnetAddress{Network: bacnet.BroadcastDNET}, false, NormalPriority, []byte{0x10, 0x08})
				time.Sleep(time.Millisecond)
			}
		}
	}()
	for i := 0; i < 20; i++ {
		v := newTestNet(t, 100+i, 1000+i)
		v.port.SetNetworkEntity(r)
		if err := r.AddPort(v.port); err != nil {
			t.Fatal(err)
		}
		_ = r.GetMaxPDULength(bacnet.NetworkNumber(1000 + i))
		if err := r.RemovePort(100 + i); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()
}
