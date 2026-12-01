package gateway

import (
	"testing"
	"time"
)

// A device that does not report in time goes offline, and comes back with
// its next report (ASHRAE 135 H.2.1.5).
func TestGatewayReportTimeout(t *testing.T) {
	f := newFixture(t)
	vn, _ := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: virtNet})
	vd := addMeter(t, vn, 7, 1.5)
	mustStart(t, f.gw)
	f.waitRemote(t, 7)

	const timeout = 150 * time.Millisecond
	vd.SetReportTimeout(timeout)
	waitOnline := func(want bool, within time.Duration) {
		t.Helper()
		deadline := time.Now().Add(within)
		for vd.Online() != want && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if vd.Online() != want {
			t.Fatalf("Online() = %v, want %v", !want, want)
		}
	}

	// Reports in time keep the device online.
	for range 4 {
		time.Sleep(timeout / 2)
		vd.Reported()
	}
	waitOnline(true, 0)

	waitOnline(false, 4*timeout)
	expectSilence(t, "ReadProperty to a device that missed its report",
		func() error { _, err := f.readPV(t, vd.Address(), 300*time.Millisecond); return err }())

	start := time.Now()
	vd.Reported()
	waitOnline(true, 0)
	if !f.waitIAm(7, start, 2*time.Second) {
		t.Error("no I-Am when the device reported again")
	}
	if v, err := f.readPV(t, vd.Address(), 2*time.Second); err != nil || v != float32(1.5) {
		t.Errorf("ReadProperty after the report: %v, %v", v, err)
	}

	// Disabled: the device stays online.
	vd.SetReportTimeout(0)
	time.Sleep(2 * timeout)
	waitOnline(true, 0)

	// A removed device's deadline does nothing.
	vd.SetReportTimeout(timeout)
	if err := vn.RemoveDevice(7); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * timeout)
	waitOnline(true, 0)
}

// Removing a virtual network stops the report deadlines of its devices.
func TestGatewayReportTimeoutRemoveNetwork(t *testing.T) {
	f := newFixture(t)
	vn, _ := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: virtNet})
	vd := addMeter(t, vn, 7, 1.5)
	mustStart(t, f.gw)

	const timeout = 100 * time.Millisecond
	vd.SetReportTimeout(timeout)
	if err := f.gw.RemoveVirtualNetwork(virtNet); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * timeout)
	if !vd.Online() {
		t.Error("the deadline of a device of a removed network took it offline")
	}
}
