package gateway

import (
	"slices"
	"testing"
	"time"
)

// The I-Am of the gateway's devices are spaced out, at Start and in answer
// to a global Who-Is, and an offline device's waiting I-Am is not sent
// (ASHRAE 135 H.2.2.2, H.2.2.1).
func TestGatewayAnnounceInterval(t *testing.T) {
	f := newFixture(t)
	vn, _ := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: virtNet})
	instances := []uint32{1, 2, 3, 4}
	devices := make([]*VirtualDevice, len(instances))
	for i, n := range instances {
		devices[i] = addMeter(t, vn, n, 0)
	}
	const interval = 60 * time.Millisecond
	f.gw.SetAnnounceInterval(interval)

	checkSpacing := func(start time.Time, want []uint32) {
		t.Helper()
		times := make([]time.Time, 0, len(want))
		for _, n := range want {
			if !f.waitIAm(n, start, 2*time.Second) {
				t.Fatalf("no I-Am from device %d", n)
			}
			times = append(times, f.db.GetRemoteDeviceByInstance(n).AnnouncementTime())
		}
		slices.SortFunc(times, func(a, b time.Time) int { return a.Compare(b) })
		for i := 1; i < len(times); i++ {
			if gap := times[i].Sub(times[i-1]); gap < interval*8/10 {
				t.Errorf("I-Am %d and %d received %v apart, want about %v", i-1, i, gap, interval)
			}
		}
	}

	start := time.Now()
	mustStart(t, f.gw)
	if time.Since(start) > interval {
		t.Errorf("Start took %v: it waits for the announcements", time.Since(start))
	}
	checkSpacing(start, instances)
	time.Sleep(interval) // let the pacer go idle

	// A device goes offline while its I-Am waits: it is not sent.
	start = time.Now()
	if err := f.client.WhoIs(nil, nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(interval / 2) // the first I-Am is out, the next one waits
	var waiting *VirtualDevice
	var others []uint32
	for _, d := range devices {
		if waiting == nil && !f.iAmSince(d.Instance(), start) {
			waiting = d
			continue
		}
		others = append(others, d.Instance())
	}
	if waiting == nil {
		t.Fatal("all the I-Am sent at once")
	}
	waiting.SetOnline(false)
	checkSpacing(start, others)
	if f.waitIAm(waiting.Instance(), start, 2*interval) {
		t.Error("offline device sent its waiting I-Am")
	}
}
