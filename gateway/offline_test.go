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
	"github.com/REQUEA/bacnet/servicelayer"
)

// expectSilence fails unless err is the error of a request that got no
// answer at all: no Error, Reject or Abort (ASHRAE 135 H.2.2.1).
func expectSilence(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: answered, want no answer", what)
		return
	}
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, servicelayer.ErrNoResponse) {
		t.Errorf("%s: %v, want no answer", what, err)
	}
}

// iAmSince reports whether an I-Am for instance arrived since start.
func (f *fixture) iAmSince(instance uint32, start time.Time) bool {
	d := f.db.GetRemoteDeviceByInstance(instance)
	return d != nil && !d.AnnouncementTime().Before(start)
}

// waitIAm waits up to wait for an I-Am for instance sent since start.
func (f *fixture) waitIAm(instance uint32, start time.Time, wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if f.iAmSince(instance, start) {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

func TestGatewayOfflineDevice(t *testing.T) {
	f := newFixture(t)
	vn, _ := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: virtNet})
	online := addMeter(t, vn, 1, 11.5)
	offline, err := vn.AddDevice(VirtualDeviceConfig{Device: newDevice(2, "Meter"), Offline: true})
	if err != nil {
		t.Fatal(err)
	}
	ai := objectmodel.NewAnalogInputObject(1, "Energy", bacnet.NoUnits)
	ai.SetPresentValue(22.5)
	if err := offline.AddObject(ai); err != nil {
		t.Fatal(err)
	}
	if offline.Online() || !online.Online() {
		t.Fatalf("Online() = %v and %v, want false and true", offline.Online(), online.Online())
	}
	start := time.Now()
	mustStart(t, f.gw)

	// Start announces the online device only, and only it answers Who-Is.
	f.waitRemote(t, 1)
	if err := f.client.WhoIs(nil, nil); err != nil {
		t.Fatal(err)
	}
	if f.waitIAm(2, start, 300*time.Millisecond) {
		t.Error("offline device sent I-Am")
	}
	if _, err := f.client.FindObject(servicelayer.NewWhoHasRequestByName("Energy"), 300*time.Millisecond); err != nil {
		t.Fatal(err)
	}

	read := func(d *VirtualDevice) (any, error) { return f.readPV(t, d.Address(), 500*time.Millisecond) }
	expectSilence(t, "ReadProperty to the offline device", func() error { _, err := read(offline); return err }())
	if v, err := read(online); err != nil || v != float32(11.5) {
		t.Errorf("online device: %v, %v", v, err)
	}

	// Back online: the device announces itself and answers again.
	start = time.Now()
	offline.SetOnline(true)
	if !f.waitIAm(2, start, 2*time.Second) {
		t.Fatal("no I-Am when the device came back online")
	}
	if v, err := read(offline); err != nil || v != float32(22.5) {
		t.Errorf("device back online: %v, %v", v, err)
	}
	start = time.Now()
	offline.SetOnline(true) // no change: no I-Am
	if f.waitIAm(2, start, 200*time.Millisecond) {
		t.Error("I-Am sent by SetOnline(true) on an online device")
	}

	// Offline again: silent at once.
	offline.SetOnline(false)
	expectSilence(t, "ReadProperty after SetOnline(false)", func() error { _, err := read(offline); return err }())
}

// A request that fails because the field device cannot be reached gets no
// answer, while an error chosen by the application is still returned.
func TestGatewayCommunicationFailureIsSilent(t *testing.T) {
	f := newFixture(t)
	vn, _ := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: virtNet})
	vd, err := vn.AddDevice(VirtualDeviceConfig{Device: newDevice(9, "Thermostat")})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	fieldErr := errors.New("field bus timeout")
	setpoint := float32(21)
	sp := objectmodel.NewAnalogValueObject(1, "Setpoint", bacnet.DegreesCelsius)
	_ = sp.SetProperty(bacnet.PresentValue, objectmodel.NewRealFuncProperty(
		func() (float32, error) { mu.Lock(); defer mu.Unlock(); return setpoint, fieldErr },
		func(v float32) error {
			mu.Lock()
			defer mu.Unlock()
			if fieldErr != nil {
				return fieldErr
			}
			if v > 30 {
				return objectmodel.NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange, nil)
			}
			setpoint = v
			return nil
		},
	))
	if err := vd.AddObject(sp); err != nil {
		t.Fatal(err)
	}
	mustStart(t, f.gw)

	call := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), 500*time.Millisecond)
	}
	read := func() (any, error) {
		ctx, cancel := call()
		defer cancel()
		return f.client.ReadProperty(ctx, vd.Address(), uint16(bacnet.AnalogValue), 1, bacnet.PresentValue, nil)
	}
	rpm := func() error {
		ctx, cancel := call()
		defer cancel()
		var oid encoding.BACnetObjectIdentifier
		oid.SetFromValues(uint16(bacnet.AnalogValue), 1)
		var pid encoding.BACnetPropertyIdentifier
		pid.SetValue(uint32(bacnet.PresentValue))
		_, err := f.client.ReadPropertyMultiple(ctx, vd.Address(), []servicelayer.ReadAccessSpec{{
			ObjectIdentifier: oid,
			PropertyRefs:     []servicelayer.PropertyReference{{PropertyIdentifier: pid}},
		}})
		return err
	}
	write := func(v float32) error {
		ctx, cancel := call()
		defer cancel()
		r := &encoding.Real{}
		r.SetValue(v)
		b, _ := r.MarshalPrimitive()
		return f.client.WriteProperty(ctx, vd.Address(), uint16(bacnet.AnalogValue), 1, bacnet.PresentValue, nil, b, nil)
	}

	// The getter never succeeded: no value to return.
	expectSilence(t, "ReadProperty", func() error { _, err := read(); return err }())
	expectSilence(t, "ReadPropertyMultiple", rpm())
	expectSilence(t, "WriteProperty", write(22))
	if !vd.Online() {
		t.Error("a communication failure took the device offline")
	}

	mu.Lock()
	fieldErr = nil
	mu.Unlock()
	if v, err := read(); err != nil || v != float32(21) {
		t.Errorf("ReadProperty with the field device back: %v, %v", v, err)
	}
	var er *servicelayer.ErrorResponse
	if err := write(80); !errors.As(err, &er) || er.Code != bacnet.ValueOutOfRange {
		t.Errorf("WriteProperty refused by the application: %v, want ValueOutOfRange", err)
	}

	// The field device lost again: reads return the last value, flagged.
	mu.Lock()
	fieldErr = errors.New("field bus timeout")
	mu.Unlock()
	if v, err := read(); err != nil || v != float32(21) {
		t.Errorf("ReadProperty with a cached value: %v, %v", v, err)
	}
	expectSilence(t, "WriteProperty", write(22))
}
