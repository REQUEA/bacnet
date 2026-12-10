package servicelayer

import (
	"errors"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/objectmodel"
)

func marshalPrimitive(t *testing.T, v encoding.Marshalable) []byte {
	t.Helper()
	b, err := v.MarshalPrimitive()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Present_Value changes smaller than the object's COV_Increment since the
// last notification are not reported, for an Analog Value (REAL increment)
// and an Integer Value (Unsigned increment).
func TestCOVIncrementOfObject(t *testing.T) {
	integer := func(v int32) encoding.Marshalable { i := &encoding.Integer{}; i.SetValue(v); return i }
	unsigned := func(v uint64) encoding.Marshalable { u := &encoding.Unsigned{}; u.SetValue(v); return u }
	realValue := func(v float32) encoding.Marshalable { r := &encoding.Real{}; r.SetValue(v); return r }
	for _, c := range []struct {
		name      string
		obj       objectmodel.Object
		objType   bacnet.ObjectType
		increment encoding.Marshalable
		values    []encoding.Marshalable // written in turn
		notified  []bool                 // whether each write is reported
	}{
		{
			"Analog Value", objectmodel.NewAnalogValueObject(1, "AV", bacnet.NoUnits), bacnet.AnalogValue,
			realValue(1), []encoding.Marshalable{realValue(0.5), realValue(1.2), realValue(1.9), realValue(0.1)},
			[]bool{false, true, false, true},
		},
		{
			"Integer Value", objectmodel.NewIntegerValueObject(1, "IV", 0, bacnet.NoUnits), bacnet.IntegerValue,
			unsigned(5), []encoding.Marshalable{integer(4), integer(-5), integer(-1), integer(-10)},
			[]bool{false, true, false, true},
		},
		{
			"Positive Integer Value", objectmodel.NewPositiveIntegerValueObject(1, "PIV", 0, bacnet.NoUnits), bacnet.PositiveIntegerValue,
			unsigned(5), []encoding.Marshalable{unsigned(4), unsigned(5), unsigned(9), unsigned(10)},
			[]bool{false, true, false, true},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			client, server, serverAddr := makeLoopbackPair(t)
			registerCOVServices(client)
			registerCOVServices(server)
			if err := server.AddObject(server.Device(), c.obj); err != nil {
				t.Fatal(err)
			}
			received := make(chan COVNotificationRequest, 8)
			client.SetCOVNotificationCallback(func(n COVNotificationRequest) { received <- n })
			write := func(prop bacnet.PropertyIdentifier, v encoding.Marshalable) error {
				ctx, cancel := reqCtx(t)
				defer cancel()
				return client.WriteProperty(ctx, serverAddr, uint16(c.objType), 1, prop, nil, marshalPrimitive(t, v), nil)
			}
			if err := write(bacnet.CovIncrement, c.increment); err != nil {
				t.Fatalf("writing COV_Increment: %v", err)
			}
			ctx, cancel := reqCtx(t)
			defer cancel()
			if err := client.SubscribeCOV(ctx, serverAddr, 1, uint16(c.objType), 1, false, 60); err != nil {
				t.Fatal(err)
			}
			select {
			case <-received: // initial notification: value 0
			case <-time.After(time.Second):
				t.Fatal("no initial notification")
			}
			for i, v := range c.values {
				if err := write(bacnet.PresentValue, v); err != nil {
					t.Fatal(err)
				}
				select {
				case <-received:
					if !c.notified[i] {
						t.Errorf("write %d reported, below the increment", i)
					}
				case <-time.After(150 * time.Millisecond):
					if c.notified[i] {
						t.Errorf("write %d not reported", i)
					}
				}
			}
		})
	}
}

// COV_Increment cannot be negative.
func TestCOVIncrementNegative(t *testing.T) {
	client, server, serverAddr := makeLoopbackPair(t)
	if err := server.AddObject(server.Device(), objectmodel.NewAnalogValueObject(1, "AV", bacnet.NoUnits)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := reqCtx(t)
	defer cancel()
	err := client.WriteProperty(ctx, serverAddr, uint16(bacnet.AnalogValue), 1, bacnet.CovIncrement, nil, marshalReal(-1), nil)
	var e *ErrorResponse
	if !errors.As(err, &e) || e.Code != bacnet.ValueOutOfRange {
		t.Errorf("negative COV_Increment: %v, want ValueOutOfRange", err)
	}
}
