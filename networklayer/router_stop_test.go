package networklayer

import (
	"bytes"
	"errors"
	"runtime"
	"testing"

	"github.com/REQUEA/bacnet"
)

// routingGoroutines counts the goroutines running RouterNetworkEntity.route.
func routingGoroutines() int {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			return bytes.Count(buf[:n], []byte("(*RouterNetworkEntity).route("))
		}
		buf = make([]byte, 2*len(buf))
	}
}

// Rebuilding a node, as a configuration reload does, leaves no routing
// goroutine behind.
func TestRouterStopEndsRoutingGoroutine(t *testing.T) {
	before := routingGoroutines()
	for range 20 {
		a, b := newTestNet(t, 1, 10), newTestNet(t, 2, 20)
		r := startedRouter(t, a, b)
		a.send(t, appNPDU(addr(20, 0x01), nil))
		expectAppNPDU(t, b.rx)
		r.Stop()
		a.vnet.Close()
		b.vnet.Close()
	}
	if n := routingGoroutines() - before; n != 0 {
		t.Errorf("%d routing goroutines left after Stop", n)
	}
}

func TestRouterStop(t *testing.T) {
	a, b := newTestNet(t, 1, 10), newTestNet(t, 2, 20)
	r := newTestRouter(t, a, b)
	r.Stop() // not started: no effect

	r.Start()
	drain(a.rx)
	drain(b.rx)
	r.Stop()
	r.Stop() // already stopped: no effect

	// Stopped: nothing is routed, and local sends to a remote network are
	// refused.
	a.send(t, appNPDU(addr(20, 0x01), nil))
	expectNoAppNPDU(t, b.rx)
	err := r.NUnitDataRequest(addr(20, 0x01), false, NormalPriority, []byte{0x10, 0x08})
	if !errors.Is(err, ErrRouterStopped) {
		t.Errorf("NUnitDataRequest after Stop: %v, want ErrRouterStopped", err)
	}
	err = r.NUnitDataRequest(&bacnet.BACnetAddress{Network: bacnet.BroadcastDNET}, false, NormalPriority, []byte{0x10, 0x08})
	if !errors.Is(err, ErrRouterStopped) {
		t.Errorf("global broadcast after Stop: %v, want ErrRouterStopped", err)
	}

	// Started again: it routes again.
	r.Start()
	drain(a.rx)
	drain(b.rx)
	a.send(t, appNPDU(addr(20, 0x01), nil))
	expectAppNPDU(t, b.rx)
	r.Stop()
}
