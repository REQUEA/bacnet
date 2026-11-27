package gateway

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/objectmodel"
)

// settledGoroutines waits until the number of goroutines stops going down,
// and returns it.
func settledGoroutines() int {
	n := runtime.NumGoroutine()
	for range 50 {
		time.Sleep(20 * time.Millisecond)
		m := runtime.NumGoroutine()
		if m >= n {
			return m
		}
		n = m
	}
	return n
}

// Transactions end their goroutine when they end, whatever the outcome:
// a plain or segmented answer, an error, a network reject, or a timeout.
func TestTransactionsDoNotLeakGoroutines(t *testing.T) {
	f := newFixture(t)
	vn, err := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: virtNet})
	if err != nil {
		t.Fatal(err)
	}
	vd := addMeter(t, vn, 42, 1)
	if err := vd.AddObject(objectmodel.NewCharacterStringValueObject(1, "Long", strings.Repeat("x", 2000))); err != nil {
		t.Fatal(err)
	}
	mustStart(t, f.gw)
	f.waitRemote(t, 42)

	read := func(dest *bacnet.BACnetAddress, objType bacnet.ObjectType, timeout time.Duration) error {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		_, err := f.client.ReadProperty(ctx, dest, uint16(objType), 1, bacnet.PresentValue, nil)
		return err
	}
	// Warm up: caches, pools and the first transactions.
	_ = read(vd.Address(), bacnet.AnalogInput, time.Second)
	before := settledGoroutines()

	const n = 100
	for range n {
		if err := read(vd.Address(), bacnet.AnalogInput, time.Second); err != nil {
			t.Fatal(err)
		}
		if err := read(vd.Address(), bacnet.CharacterstringValue, time.Second); err != nil { // segmented
			t.Fatal(err)
		}
		if err := read(vd.Address(), bacnet.BinaryInput, time.Second); err == nil { // Error PDU
			t.Fatal("read of an unknown object succeeded")
		}
		unknown := &bacnet.BACnetAddress{Network: 777, Mac: &bacnet.AbstractMAC{0x01}}
		if err := read(unknown, bacnet.AnalogInput, time.Second); err == nil { // network reject
			t.Fatal("read from an unknown network succeeded")
		}
	}
	// A request nobody answers ends at the client's timeout (3 s).
	absent := &bacnet.BACnetAddress{Network: virtNet, Mac: &bacnet.AbstractMAC{0x00, 0x00, 0x99}}
	if err := read(absent, bacnet.AnalogInput, 5*time.Second); err == nil {
		t.Fatal("read from an absent device succeeded")
	}

	after := settledGoroutines()
	// Some slack for runtime and timer goroutines; a leak is several per request.
	if after > before+10 {
		t.Errorf("%d goroutines before %d requests, %d after", before, 4*n+1, after)
	}
}
