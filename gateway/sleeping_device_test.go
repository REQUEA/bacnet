package gateway

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/objectmodel"
)

// sleeper is a non-BACnet device that sleeps: it takes writes only awake,
// and the gateway reads its values from a cache it reports to.
type sleeper struct {
	mu       sync.Mutex
	awake    bool
	setpoint float32 // on the device
	cached   float32 // last value reported to the gateway
}

func (s *sleeper) get() (float32, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.cached, nil }
func (s *sleeper) set(v float32) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.awake {
		return errors.New("device asleep")
	}
	s.setpoint, s.cached = v, v
	return nil
}

// A write to a sleeping device is acknowledged at once, read back, and
// reaches the device when it wakes up (ASHRAE 135 H.2.1.1, H.2.1.5).
func TestGatewaySleepingDeviceWrite(t *testing.T) {
	f := newFixture(t)
	vn, _ := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: virtNet})
	vd, err := vn.AddDevice(VirtualDeviceConfig{Device: newDevice(9, "Valve")})
	if err != nil {
		t.Fatal(err)
	}
	dev := &sleeper{setpoint: 20, cached: 20}
	pending := make(chan struct{}, 4)
	sp := objectmodel.NewAnalogValueObject(1, "Setpoint", bacnet.DegreesCelsius)
	_ = sp.SetProperty(bacnet.PresentValue, objectmodel.NewRealFuncProperty(dev.get, dev.set).
		WithWriteBehind(func() { pending <- struct{}{} }))
	if err := vd.AddObject(sp); err != nil {
		t.Fatal(err)
	}
	mustStart(t, f.gw)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	r := &encoding.Real{}
	r.SetValue(23)
	b, _ := r.MarshalPrimitive()
	if err := f.client.WriteProperty(ctx, vd.Address(), uint16(bacnet.AnalogValue), 1, bacnet.PresentValue, nil, b, nil); err != nil {
		t.Fatalf("WriteProperty to a sleeping device: %v", err)
	}
	select {
	case <-pending:
	default:
		t.Error("application not told of the pending write")
	}
	if v, err := f.read(t, vd.Address(), bacnet.AnalogValue, 1, bacnet.PresentValue); err != nil || v != float32(23) {
		t.Errorf("Present_Value after the write: %v, %v; want 23", v, err)
	}

	// Still asleep: the write stays pending.
	if err := vd.Device().FlushWrites(); err == nil {
		t.Error("FlushWrites succeeded with the device asleep")
	}

	dev.mu.Lock()
	dev.awake = true
	dev.mu.Unlock()
	if err := vd.Device().FlushWrites(); err != nil {
		t.Fatal(err)
	}
	dev.mu.Lock()
	got := dev.setpoint
	dev.mu.Unlock()
	if got != 23 {
		t.Errorf("device setpoint %v after wake-up, want 23", got)
	}
	if v, err := f.read(t, vd.Address(), bacnet.AnalogValue, 1, bacnet.PresentValue); err != nil || v != float32(23) {
		t.Errorf("Present_Value after wake-up: %v, %v; want 23", v, err)
	}
}
