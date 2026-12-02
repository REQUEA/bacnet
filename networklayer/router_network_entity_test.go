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

	for _, id := range []int{0, -1, 256} {
		if err := r.AddPort(NewPort(id, 30, nil)); !errors.Is(err, ErrInvalidPortID) {
			t.Errorf("port ID %d: got %v", id, err)
		}
	}
	if err := r.AddPort(NewPort(255, 30, nil)); err != nil {
		t.Errorf("port ID 255: %v", err)
	}
	if err := r.RemovePort(255); err != nil {
		t.Fatal(err)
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

	// The entry does not name the next router on port 2: the router asks for
	// it there, and learns it from the answer.
	if got := networksIn(expectNetMsg(t, b.rx, WhoIsRouterToNetwork)); !slices.Equal(got, []bacnet.NetworkNumber{3000}) {
		t.Errorf("Who-Is-Router-To-Network on port 2 for %v, want [3000]", got)
	}
	iam := NewNPDU().SetNetworkMessageType(IAmRouterToNetwork)
	iam.data = []byte{0x0B, 0xB8}
	b.send(t, iam)
	deadline := time.Now().Add(time.Second)
	for {
		entry, _ = r.lookupRoute(3000)
		if entry.NextHop != nil && bytes.Equal(entry.NextHop.GetBytes(), []byte{0x01}) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("next router to 3000 = %v, want 01", entry.NextHop)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if entry.Port != b.port {
		t.Errorf("route to 3000 moved to port %d", entry.Port.ID)
	}
}

// An Initialize-Routing-Table entry for a route already known through the
// same port keeps its next router.
func TestRouterInitializeRoutingTableKeepsNextHop(t *testing.T) {
	a, b := newTestNet(t, 1, 10), newTestNet(t, 2, 20)
	r := newTestRouter(t, a, b)
	r.updateRoutingTable(4000, &linklayer.VirtualMAC{0x07}, b.port)

	irt := NewNPDU().SetNetworkMessageType(InitializeRoutingTable)
	irt.data = []byte{1, 0x0F, 0xA0, 2, 0} // network 4000 on port 2
	a.send(t, irt)
	expectNetMsg(t, a.rx, InitializeRoutingTableAck)

	entry, ok := r.lookupRoute(4000)
	if !ok || entry.Port != b.port || entry.NextHop == nil || !bytes.Equal(entry.NextHop.GetBytes(), []byte{0x07}) {
		t.Errorf("route to 4000 = %+v, want port 2 through 07", entry)
	}
	expectNoNetMsg(t, b.rx, WhoIsRouterToNetwork)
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

// expectAppNPDU waits for an NPDU carrying an APDU, skipping network messages.
func expectAppNPDU(t *testing.T, c npduCapture) *NPDU {
	t.Helper()
	deadline := time.After(time.Second)
	for {
		select {
		case n := <-c:
			if !n.IsNetworkMessage() {
				return n
			}
		case <-deadline:
			t.Fatal("timed out waiting for an APDU")
			return nil
		}
	}
}

func expectNoAppNPDU(t *testing.T, c npduCapture) {
	t.Helper()
	deadline := time.After(100 * time.Millisecond)
	for {
		select {
		case n := <-c:
			if !n.IsNetworkMessage() {
				t.Fatalf("unexpected APDU: %v", n)
			}
		case <-deadline:
			return
		}
	}
}

// appNPDU builds an NPDU with an APDU for dest, optionally with a source.
func appNPDU(dest, source *bacnet.BACnetAddress) *NPDU {
	n := NewNPDU().SetDest(dest).SetSource(source)
	n.data = []byte{0x10, 0x08} // Who-Is
	return n
}

func addr(network bacnet.NetworkNumber, mac ...byte) *bacnet.BACnetAddress {
	m := linklayer.VirtualMAC(mac)
	return &bacnet.BACnetAddress{Network: network, Mac: &m}
}

func sameAddr(a *bacnet.BACnetAddress, network bacnet.NetworkNumber, mac ...byte) bool {
	return a != nil && a.Network == network && a.Mac != nil && bytes.Equal(a.Mac.GetBytes(), mac)
}

func startedRouter(t *testing.T, nets ...*testNet) *RouterNetworkEntity {
	t.Helper()
	r := newTestRouter(t, nets...)
	r.Start()
	for _, n := range nets {
		drain(n.rx)
	}
	return r
}

func TestRouterSourceAddress(t *testing.T) {
	a, b := newTestNet(t, 1, 10), newTestNet(t, 2, 20)
	startedRouter(t, a, b)

	t.Run("added for a sender on a connected network", func(t *testing.T) {
		a.send(t, appNPDU(addr(20, 0x01), nil))
		if n := expectAppNPDU(t, b.rx); !sameAddr(n.Source, 10, 0x01) {
			t.Errorf("SNET/SADR = %v, want 10/01", n.Source)
		}
	})
	t.Run("kept when already present", func(t *testing.T) {
		a.send(t, appNPDU(addr(20, 0x01), addr(5, 0x09)))
		if n := expectAppNPDU(t, b.rx); !sameAddr(n.Source, 5, 0x09) {
			t.Errorf("SNET/SADR = %v, want 5/09 from the originator", n.Source)
		}
	})
	t.Run("global broadcast from a remote network", func(t *testing.T) {
		a.send(t, appNPDU(&bacnet.BACnetAddress{Network: bacnet.BroadcastDNET}, addr(5, 0x09)))
		if n := expectAppNPDU(t, b.rx); !sameAddr(n.Source, 5, 0x09) {
			t.Errorf("SNET/SADR = %v, want 5/09", n.Source)
		}
		// Network 5 is not a port: the broadcast must still not be sent back
		// on the port it arrived on.
		expectNoAppNPDU(t, a.rx)
	})
}

func TestRouterUnknownNetworkSearchesRoute(t *testing.T) {
	a, b := newTestNet(t, 1, 10), newTestNet(t, 2, 20)
	r := startedRouter(t, a, b)

	// No route to 777: the NPDU is rejected right away, not held.
	a.send(t, appNPDU(addr(777, 0x42), nil))
	rej := expectNetMsg(t, a.rx, RejectMessageToNetwork)
	if !bytes.Equal(rej.data, []byte{byte(RejectReasonNoRoute), 0x03, 0x09}) {
		t.Errorf("reject payload = % x, want 01 03 09", rej.data)
	}
	query := expectNetMsg(t, b.rx, WhoIsRouterToNetwork)
	if got := networksIn(query); !slices.Equal(got, []bacnet.NetworkNumber{777}) {
		t.Fatalf("Who-Is-Router-To-Network for %v, want [777]", got)
	}
	expectNoNetMsg(t, a.rx, WhoIsRouterToNetwork) // not on the port the NPDU came from
	expectNoAppNPDU(t, b.rx)

	// The station on network 20 is a router to 777.
	iam := NewNPDU().SetNetworkMessageType(IAmRouterToNetwork)
	iam.data = []byte{0x03, 0x09}
	b.send(t, iam)
	waitFor(t, "route to 777 learned", func() bool {
		_, ok := r.lookupRoute(777)
		return ok
	})

	// The originator retries; the router now forwards.
	a.send(t, appNPDU(addr(777, 0x42), nil))
	n := expectAppNPDU(t, b.rx)
	if !n.IsDestPresent() || !sameAddr(n.Destination, 777, 0x42) {
		t.Errorf("forwarded DNET/DADR = %v, want 777/42", n.Destination)
	}
	if !sameAddr(n.Source, 10, 0x01) {
		t.Errorf("forwarded SNET/SADR = %v, want 10/01", n.Source)
	}
	expectNoNetMsg(t, a.rx, RejectMessageToNetwork)
}

func TestRouterUnknownNetworkRejected(t *testing.T) {
	a, b := newTestNet(t, 1, 10), newTestNet(t, 2, 20)
	startedRouter(t, a, b)

	t.Run("originator on the arrival network", func(t *testing.T) {
		a.send(t, appNPDU(addr(888, 0x42), nil))
		rej := expectNetMsg(t, a.rx, RejectMessageToNetwork)
		if !bytes.Equal(rej.data, []byte{byte(RejectReasonNoRoute), 0x03, 0x78}) {
			t.Errorf("reject payload = % x, want 01 03 78", rej.data)
		}
		if rej.IsDestPresent() {
			t.Errorf("reject to a local originator has DNET %v", rej.Destination)
		}
	})
	t.Run("originator behind another router", func(t *testing.T) {
		a.send(t, appNPDU(addr(889, 0x42), addr(5, 0x09)))
		rej := expectNetMsg(t, a.rx, RejectMessageToNetwork)
		if !sameAddr(rej.Destination, 5, 0x09) {
			t.Errorf("reject DNET/DADR = %v, want 5/09", rej.Destination)
		}
		if !bytes.Equal(rej.data, []byte{byte(RejectReasonNoRoute), 0x03, 0x79}) {
			t.Errorf("reject payload = % x, want 01 03 79", rej.data)
		}
	})
	t.Run("a reject is never rejected", func(t *testing.T) {
		msg := NewRejectMessageToNetworkNPDU(RejectReasonNoRoute, 1).SetDest(addr(890, 0x42))
		a.send(t, msg)
		expectNoNetMsg(t, a.rx, RejectMessageToNetwork)
	})
}

// waitFor polls cond until it holds, and fails after a second.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// settle gives the router time to handle what was sent to it, for checks
// that something did not happen.
func settle() { time.Sleep(50 * time.Millisecond) }

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func netMsg(typ NetworkMessageType, data ...byte) *NPDU {
	n := NewNPDU().SetNetworkMessageType(typ)
	n.data = data
	return n
}

func TestRouterRejectNoRoute(t *testing.T) {
	a, b := newTestNet(t, 1, 10), newTestNet(t, 2, 20)
	r := startedRouter(t, a, b)
	// The station on b is 01.
	r.updateRoutingTable(500, &linklayer.VirtualMAC{0x01}, b.port)
	r.updateRoutingTable(600, &linklayer.VirtualMAC{0x07}, b.port)
	r.updateRoutingTable(700, &linklayer.VirtualMAC{0x01}, b.port)
	r.updateRoutingTable(800, &linklayer.VirtualMAC{0x01}, b.port)
	gone := func(dnet bacnet.NetworkNumber) func() bool {
		return func() bool { _, ok := r.lookupRoute(dnet); return !ok }
	}

	t.Run("from the next hop drops the route", func(t *testing.T) {
		b.send(t, NewRejectMessageToNetworkNPDU(RejectReasonNoRoute, 500))
		waitFor(t, "route to 500 dropped", gone(500))
	})
	t.Run("from another station is ignored", func(t *testing.T) {
		b.send(t, NewRejectMessageToNetworkNPDU(RejectReasonNoRoute, 600))
		settle()
		if gone(600)() {
			t.Error("route to 600 dropped after a reject from a station that is not its next hop")
		}
	})
	t.Run("relayed reject drops the route and is forwarded", func(t *testing.T) {
		b.send(t, NewRejectMessageToNetworkNPDU(RejectReasonNoRoute, 700).SetDest(addr(10, 0x01)))
		waitFor(t, "route to 700 dropped", gone(700))
		rej := expectNetMsg(t, a.rx, RejectMessageToNetwork)
		if !bytes.Equal(rej.data, []byte{byte(RejectReasonNoRoute), 0x02, 0xbc}) {
			t.Errorf("forwarded reject payload = % x, want 01 02 bc", rej.data)
		}
	})
	t.Run("other reasons keep the route", func(t *testing.T) {
		b.send(t, NewRejectMessageToNetworkNPDU(RejectReasonOther, 800))
		settle()
		if gone(800)() {
			t.Error("route to 800 dropped after a reject with reason 0")
		}
	})
}

func TestRouterBusyRoute(t *testing.T) {
	a, b := newTestNet(t, 1, 10), newTestNet(t, 2, 20)
	r := newTestRouter(t, a, b)
	clock := &fakeClock{now: time.Unix(1000, 0)}
	r.now = clock.Now
	r.Start()
	drain(a.rx)
	drain(b.rx)
	r.updateRoutingTable(500, &linklayer.VirtualMAC{0x01}, b.port) // 0x01f4
	r.updateRoutingTable(600, &linklayer.VirtualMAC{0x01}, b.port)
	r.updateRoutingTable(900, &linklayer.VirtualMAC{0x07}, b.port)
	busy := func(dnet bacnet.NetworkNumber) func() bool {
		return func() bool { e, ok := r.lookupRoute(dnet); return ok && e.Busy(clock.Now()) }
	}
	notBusy := func(dnet bacnet.NetworkNumber) func() bool {
		return func() bool { return !busy(dnet)() }
	}
	expectForwarded := func(t *testing.T) {
		t.Helper()
		a.send(t, appNPDU(addr(500, 0x42), nil))
		expectAppNPDU(t, b.rx)
		expectNoNetMsg(t, a.rx, RejectMessageToNetwork)
	}
	expectBusyReject := func(t *testing.T) {
		t.Helper()
		a.send(t, appNPDU(addr(500, 0x42), nil))
		rej := expectNetMsg(t, a.rx, RejectMessageToNetwork)
		if !bytes.Equal(rej.data, []byte{byte(RejectReasonRouterBusy), 0x01, 0xf4}) {
			t.Errorf("reject payload = % x, want 02 01 f4", rej.data)
		}
		expectNoAppNPDU(t, b.rx)
	}

	t.Run("reject reason 2 marks the route busy for 30 s", func(t *testing.T) {
		b.send(t, NewRejectMessageToNetworkNPDU(RejectReasonRouterBusy, 500))
		waitFor(t, "route to 500 busy", busy(500))
		expectBusyReject(t)
		clock.Advance(RouterBusyTimeout - time.Second)
		expectBusyReject(t)
		clock.Advance(time.Second)
		expectForwarded(t)
	})
	t.Run("Router-Busy-To-Network for listed networks", func(t *testing.T) {
		b.send(t, netMsg(RouterBusyToNewtork, 0x02, 0x58)) // 600
		waitFor(t, "route to 600 busy", busy(600))
		if busy(500)() {
			t.Error("route to 500 busy, but not listed")
		}
		b.send(t, netMsg(RouterAvailableToNetwork, 0x02, 0x58))
		waitFor(t, "route to 600 available", notBusy(600))
	})
	t.Run("empty Router-Busy-To-Network applies to all routes through the sender", func(t *testing.T) {
		b.send(t, netMsg(RouterBusyToNewtork))
		waitFor(t, "routes busy", func() bool { return busy(500)() && busy(600)() })
		if busy(900)() {
			t.Error("route to 900 busy, but it goes through another router")
		}
		expectBusyReject(t)
		b.send(t, netMsg(RouterAvailableToNetwork, 0x01, 0xf4)) // 500 only
		waitFor(t, "route to 500 available", notBusy(500))
		if !busy(600)() {
			t.Error("route to 600 available, but not listed")
		}
		expectForwarded(t)
	})
	t.Run("from another station is ignored", func(t *testing.T) {
		b.send(t, netMsg(RouterBusyToNewtork, 0x03, 0x84)) // 900, next hop 07
		settle()
		if busy(900)() {
			t.Error("route to 900 marked busy by a station that is not its next hop")
		}
	})
}

func TestRouterBusyRelayed(t *testing.T) {
	a, b, c := newTestNet(t, 1, 10), newTestNet(t, 2, 20), newTestNet(t, 3, 30)
	r := startedRouter(t, a, b, c)
	// The station on b is 01.
	r.updateRoutingTable(500, &linklayer.VirtualMAC{0x01}, b.port) // 01f4
	r.updateRoutingTable(600, &linklayer.VirtualMAC{0x01}, b.port) // 0258
	r.updateRoutingTable(900, &linklayer.VirtualMAC{0x07}, b.port) // 0384

	expectRelay := func(t *testing.T, typ NetworkMessageType, want ...byte) {
		t.Helper()
		for _, n := range []*testNet{a, c} {
			if msg := expectNetMsg(t, n.rx, typ); !bytes.Equal(msg.data, want) {
				t.Errorf("%v relayed to network %d with % x, want % x", typ, n.port.Dnet, msg.data, want)
			}
		}
		expectNoNetMsg(t, b.rx, typ) // not back on the arrival port
	}

	t.Run("listed networks routed through the sender", func(t *testing.T) {
		b.send(t, netMsg(RouterBusyToNewtork, 0x02, 0x58, 0x02, 0xbc)) // 600, 700 (unknown)
		expectRelay(t, RouterBusyToNewtork, 0x02, 0x58)
		b.send(t, netMsg(RouterAvailableToNetwork, 0x02, 0x58))
		expectRelay(t, RouterAvailableToNetwork, 0x02, 0x58)
	})
	t.Run("empty list relayed as the networks it covers", func(t *testing.T) {
		b.send(t, netMsg(RouterBusyToNewtork))
		expectRelay(t, RouterBusyToNewtork, 0x01, 0xf4, 0x02, 0x58)
		b.send(t, netMsg(RouterAvailableToNetwork))
		expectRelay(t, RouterAvailableToNetwork, 0x01, 0xf4, 0x02, 0x58)
	})
	t.Run("not relayed when no route goes through the sender", func(t *testing.T) {
		b.send(t, netMsg(RouterBusyToNewtork, 0x03, 0x84)) // 900, next hop 07
		expectNoNetMsg(t, a.rx, RouterBusyToNewtork)
		expectNoNetMsg(t, c.rx, RouterBusyToNewtork)
	})
}

func TestRouterWhatIsNetworkNumber(t *testing.T) {
	a, b := newTestNet(t, 1, 10), newTestNet(t, 2, 20)
	startedRouter(t, a, b)
	whatIs := func() *NPDU { return NewNPDU().SetNetworkMessageType(WhatIsNetworkNumber) }

	t.Run("answered on the port it came from", func(t *testing.T) {
		a.send(t, whatIs())
		is := expectNetMsg(t, a.rx, NetworkNumberIs)
		if !bytes.Equal(is.data, []byte{0x00, 0x0a, 0x01}) {
			t.Errorf("Network-Number-Is % x, want 00 0a 01 (10, configured)", is.data)
		}
		if is.IsDestPresent() || is.IsSourcePresent() {
			t.Errorf("Network-Number-Is with DNET %v / SNET %v", is.Destination, is.Source)
		}
		expectNoNetMsg(t, b.rx, NetworkNumberIs)
	})
	t.Run("ignored with SNET", func(t *testing.T) {
		a.send(t, whatIs().SetSource(addr(5, 0x09)))
		expectNoNetMsg(t, a.rx, NetworkNumberIs)
	})
	t.Run("global broadcast neither answered nor forwarded", func(t *testing.T) {
		a.send(t, whatIs().SetDest(&bacnet.BACnetAddress{Network: bacnet.BroadcastDNET}))
		expectNoNetMsg(t, a.rx, NetworkNumberIs)
		expectNoNetMsg(t, b.rx, WhatIsNetworkNumber)
	})
	t.Run("Network-Number-Is is not forwarded", func(t *testing.T) {
		a.send(t, NewNetworkNumberIsNPDU(99, true)) // conflicts with 10: logged
		a.send(t, NewNetworkNumberIsNPDU(10, true).SetDest(&bacnet.BACnetAddress{Network: bacnet.BroadcastDNET}))
		expectNoNetMsg(t, b.rx, NetworkNumberIs)
	})
}

// A port whose number is a placeholder must not hand it to devices learning
// their network number, and a learned number is not announced as configured.
func TestRouterWhatIsNetworkNumberQuality(t *testing.T) {
	unknown, learned, configured := newTestNet(t, 1, 10), newTestNet(t, 2, 20), newTestNet(t, 3, 30)
	unknown.port.SetNetworkNumberQuality(bacnet.NetworkNumberUnknown)
	learned.port.SetNetworkNumberQuality(bacnet.NetworkNumberLearned)
	startedRouter(t, unknown, learned, configured)
	whatIs := func() *NPDU { return NewNPDU().SetNetworkMessageType(WhatIsNetworkNumber) }

	t.Run("unknown: not answered", func(t *testing.T) {
		unknown.send(t, whatIs())
		expectNoNetMsg(t, unknown.rx, NetworkNumberIs)
	})
	t.Run("learned: answered as not configured", func(t *testing.T) {
		learned.send(t, whatIs())
		is := expectNetMsg(t, learned.rx, NetworkNumberIs)
		if !bytes.Equal(is.data, []byte{0x00, 0x14, 0x00}) {
			t.Errorf("Network-Number-Is % x, want 00 14 00 (20, learned)", is.data)
		}
	})
	t.Run("configured: answered as configured", func(t *testing.T) {
		configured.send(t, whatIs())
		is := expectNetMsg(t, configured.rx, NetworkNumberIs)
		if !bytes.Equal(is.data, []byte{0x00, 0x1e, 0x01}) {
			t.Errorf("Network-Number-Is % x, want 00 1e 01 (30, configured)", is.data)
		}
	})
}

// The number another router reports for a port whose number is unknown goes
// to the handler; the port keeps its placeholder.
func TestRouterNetworkNumberHandler(t *testing.T) {
	unknown, configured := newTestNet(t, 1, 10), newTestNet(t, 2, 20)
	unknown.port.SetNetworkNumberQuality(bacnet.NetworkNumberUnknown)
	type report struct {
		port int
		n    bacnet.NetworkNumber
	}
	reports := make(chan report, 8)
	r := newTestRouter(t, unknown, configured)
	r.SetNetworkNumberHandler(func(p *Port, n bacnet.NetworkNumber) { reports <- report{p.ID, n} })
	r.Start()
	t.Cleanup(r.Stop)
	drain(unknown.rx)
	drain(configured.rx)
	expectNoReport := func(t *testing.T) {
		t.Helper()
		select {
		case got := <-reports:
			t.Errorf("unexpected report %+v", got)
		case <-time.After(100 * time.Millisecond):
		}
	}

	t.Run("request broadcast on the port", func(t *testing.T) {
		if err := r.RequestNetworkNumber(1); err != nil {
			t.Fatal(err)
		}
		if w := expectNetMsg(t, unknown.rx, WhatIsNetworkNumber); w.IsDestPresent() || w.IsSourcePresent() {
			t.Errorf("What-Is-Network-Number with DNET %v / SNET %v", w.Destination, w.Source)
		}
		expectNoNetMsg(t, configured.rx, WhatIsNetworkNumber)
		if err := r.RequestNetworkNumber(9); !errors.Is(err, ErrUnknownPort) {
			t.Errorf("RequestNetworkNumber(9) = %v, want ErrUnknownPort", err)
		}
	})
	t.Run("configured answer reported", func(t *testing.T) {
		unknown.send(t, NewNetworkNumberIsNPDU(5, true))
		select {
		case got := <-reports:
			if got != (report{1, 5}) {
				t.Errorf("report %+v, want port 1, network 5", got)
			}
		case <-time.After(time.Second):
			t.Fatal("no report")
		}
		if unknown.port.Dnet != 10 || unknown.port.NetworkNumberQuality() != bacnet.NetworkNumberUnknown {
			t.Errorf("port changed to %d, quality %d", unknown.port.Dnet, unknown.port.NetworkNumberQuality())
		}
	})
	t.Run("learned answer ignored", func(t *testing.T) {
		unknown.send(t, NewNetworkNumberIsNPDU(6, false))
		expectNoReport(t)
	})
	t.Run("not reported for a configured port", func(t *testing.T) {
		configured.send(t, NewNetworkNumberIsNPDU(7, true))
		expectNoReport(t)
	})
}

func TestNPDUProprietaryMessageType(t *testing.T) {
	n := NewNPDU().SetNetworkMessageType(0x80)
	n.VendorID = 999
	b, _ := n.MarshalBinary()
	var got NPDU
	if err := got.UnmarshalBinary(b); err != nil {
		t.Fatal(err)
	}
	if got.VendorID != 999 || len(got.data) != 0 {
		t.Errorf("vendor ID %d, data % x after round trip of message type 0x80", got.VendorID, got.data)
	}
}
