package gateway

import (
	"errors"
	"sync"
	"testing"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/objectmodel"
)

// An object of the router device whose non-BACnet device is offline returns
// a value, flagged FAULT, not an error (ASHRAE 135 H.2.3.2).
func TestGatewayRouterDeviceObjectOffline(t *testing.T) {
	f := newFixture(t)
	rd, err := f.gw.SetRouterDevice(newDevice(100, "Router"))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	fieldErr := errors.New("field bus timeout")
	ai := objectmodel.NewAnalogInputObject(1, "Temperature", bacnet.DegreesCelsius)
	_ = ai.SetProperty(bacnet.PresentValue, objectmodel.NewRealFuncProperty(
		func() (float32, error) { mu.Lock(); defer mu.Unlock(); return 19.5, fieldErr },
		nil,
	).WithInitialValue(0))
	if err := rd.AddObject(ai); err != nil {
		t.Fatal(err)
	}
	mustStart(t, f.gw)
	addr := f.waitRemote(t, 100).Address()

	check := func(want float32, fault bool) {
		t.Helper()
		v, err := f.read(t, addr, bacnet.AnalogInput, 1, bacnet.PresentValue)
		if err != nil || v != want {
			t.Fatalf("Present_Value = %v, %v; want %v", v, err, want)
		}
		v, err = f.read(t, addr, bacnet.AnalogInput, 1, bacnet.StatusFlags)
		if err != nil {
			t.Fatal(err)
		}
		// The tagged BIT STRING: tag, unused bits, then the flags, MSB first.
		b, ok := v.([]byte)
		if !ok || len(b) != 3 {
			t.Fatalf("Status_Flags = %v", v)
		}
		if got := b[2]&(0x80>>bacnet.StatusFlagFault) != 0; got != fault {
			t.Errorf("FAULT = %v, want %v", got, fault)
		}
	}
	check(0, true)
	mu.Lock()
	fieldErr = nil
	mu.Unlock()
	check(19.5, false)
}
