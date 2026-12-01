package gateway

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/objectmodel"
	"github.com/REQUEA/bacnet/servicelayer"
)

// A gateway answers many simultaneous requests, to many devices or many to
// one, without losing any (ASHRAE 135 H.2.2.3). The client's timeout is
// 3 s: a request lost on the way would only succeed after a retry.
func TestGatewayManySimultaneousRequests(t *testing.T) {
	for _, tc := range []struct {
		name               string
		devices, perDevice int
	}{
		{"many devices", 50, 30},
		{"one device, more than 256 requests", 1, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			vn, _ := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: virtNet})
			devices := make([]*VirtualDevice, 0, tc.devices)
			for i := 1; i <= tc.devices; i++ {
				devices = append(devices, addMeter(t, vn, uint32(i), float32(i)))
			}
			mustStart(t, f.gw)

			start := time.Now()
			var wg sync.WaitGroup
			var mu sync.Mutex
			failed := 0
			for _, d := range devices {
				for range tc.perDevice {
					wg.Add(1)
					go func() {
						defer wg.Done()
						v, err := f.readPV(t, d.Address(), 10*time.Second)
						if err != nil || v != float32(d.Instance()) {
							mu.Lock()
							if failed++; failed <= 3 {
								t.Errorf("device %d: %v, %v", d.Instance(), v, err)
							}
							mu.Unlock()
						}
					}()
				}
			}
			wg.Wait()
			if failed > 0 {
				t.Errorf("%d requests of %d failed", failed, tc.devices*tc.perDevice)
			}
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Errorf("%d requests took %v: some were lost and retried", tc.devices*tc.perDevice, elapsed)
			}
		})
	}
}

// A request the gateway cannot answer within APDU_Timeout, such as one
// waiting for a slow field bus, ends with an Abort the client sees
// (ASHRAE 135 H.2.1.4).
func TestGatewaySlowRequestAborted(t *testing.T) {
	f := newFixture(t)
	vn, _ := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: virtNet})
	id := bacnet.BACnetObjectIdentifier(uint32(bacnet.BacnetDevice)<<22 | 5)
	dev := objectmodel.NewDevice(objectmodel.NewDeviceObject(
		id, "Slow", bacnet.DeviceStatusOperational, "REQUEA", 0, "Slow", "1.0", "1.0",
		nil, nil, 1476, bacnet.SegmentationSupportBoth,
		500, 3, 0, 16, // APDU_Timeout 500 ms, below the client's 3 s
	))
	vd, err := vn.AddDevice(VirtualDeviceConfig{Device: dev})
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	ai := objectmodel.NewAnalogInputObject(1, "Slow input", bacnet.NoUnits)
	_ = ai.SetProperty(bacnet.PresentValue, objectmodel.NewRealFuncProperty(func() (float32, error) {
		<-release
		return 0, nil
	}, nil))
	if err := vd.AddObject(ai); err != nil {
		t.Fatal(err)
	}
	mustStart(t, f.gw)

	start := time.Now()
	_, err = f.readPV(t, vd.Address(), 5*time.Second)
	var ab *servicelayer.AbortResponse
	if !errors.As(err, &ab) || ab.Local || ab.Reason != bacnet.AbortReasonApplicationExceededReplyTime {
		t.Fatalf("ReadProperty: %v, want an abort by the server, application-exceeded-reply-time", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("abort after %v, want about the device's APDU_Timeout, 500 ms", elapsed)
	}
}

// With the same APDU_Timeout on both sides, the client gets the server's
// Abort, not its own timeout. On this in-memory network the Abort arrives at
// once, so the test passes even without the server's early abort
// (serverReplyTimeout, tested in applicationlayer): it guards the outcome,
// not the margin.
func TestGatewayAbortBeforeClientTimeout(t *testing.T) {
	f := newFixture(t)
	const apduTimeout = 300 // ms, on the client and on the virtual device
	newDev := func(instance uint32, name string) *objectmodel.Device {
		return objectmodel.NewDevice(objectmodel.NewDeviceObject(
			bacnet.BACnetObjectIdentifier(uint32(bacnet.BacnetDevice)<<22|instance), name,
			bacnet.DeviceStatusOperational, "REQUEA", 0, name, "1.0", "1.0",
			nil, nil, 1476, bacnet.SegmentationSupportBoth, apduTimeout, 3, 0, 16))
	}
	if err := f.db.AddDevice(newDev(900, "Client")); err != nil {
		t.Fatal(err)
	}
	vn, _ := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: virtNet})
	vd, err := vn.AddDevice(VirtualDeviceConfig{Device: newDev(5, "Slow")})
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	ai := objectmodel.NewAnalogInputObject(1, "Slow input", bacnet.NoUnits)
	_ = ai.SetProperty(bacnet.PresentValue, objectmodel.NewRealFuncProperty(func() (float32, error) {
		<-release
		return 0, nil
	}, nil))
	if err := vd.AddObject(ai); err != nil {
		t.Fatal(err)
	}
	mustStart(t, f.gw)

	for range 5 {
		_, err := f.readPV(t, vd.Address(), 5*time.Second)
		var ab *servicelayer.AbortResponse
		if !errors.As(err, &ab) || ab.Local || ab.Reason != bacnet.AbortReasonApplicationExceededReplyTime {
			t.Fatalf("ReadProperty: %v, want the server's abort", err)
		}
	}
}
