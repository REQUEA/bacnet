package objectmodel_test

import (
	"errors"
	"testing"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/objectmodel"
)

// countingField is a field device that counts the calls made to it.
type countingField struct {
	field
	gets, sets int
	setHook    func() // called by set, once
}

func (f *countingField) get() (float32, error) { f.gets++; return f.field.get() }
func (f *countingField) set(v float32) error {
	f.sets++
	if h := f.setHook; h != nil {
		f.setHook = nil
		h()
	}
	return f.field.set(v)
}

// newWriteBehindValue returns an Analog Value whose Present_Value keeps
// client writes, and a counter of the writes kept.
func newWriteBehindValue(t *testing.T) (*objectmodel.AnalogValueObject, *countingField, *objectmodel.RealFuncProperty, *int) {
	t.Helper()
	f := &countingField{field: field{value: 21}}
	kept := 0
	p := objectmodel.NewRealFuncProperty(f.get, f.set).WithWriteBehind(func() { kept++ })
	av := objectmodel.NewAnalogValueObject(1, "Setpoint", bacnet.DegreesCelsius)
	if err := av.SetProperty(bacnet.PresentValue, p); err != nil {
		t.Fatal(err)
	}
	return av, f, p, &kept
}

func clientWrite(t *testing.T, p objectmodel.Property, v float32) {
	t.Helper()
	r := &encoding.Real{}
	r.SetValue(v)
	b, _ := r.MarshalPrimitive()
	if err := p.UnmarshalValue(b); err != nil {
		t.Fatalf("client write: %v", err)
	}
}

func TestWriteBehind(t *testing.T) {
	_, f, p, kept := newWriteBehindValue(t)
	f.setErr = errors.New("asleep")

	clientWrite(t, p, 23)
	if f.sets != 0 || *kept != 1 {
		t.Fatalf("setter called %d times, %d writes kept; want 0 and 1", f.sets, *kept)
	}
	if v, ok := p.Pending(); !ok || v != 23 {
		t.Errorf("Pending() = %v, %v", v, ok)
	}
	gets := f.gets
	if v := realOf(t, p); v != 23 {
		t.Errorf("read %v while the write is pending, want 23", v)
	}
	if f.gets != gets {
		t.Error("getter called while a write is pending")
	}

	// The application's own writes still go to the field device at once.
	f.setErr = nil
	if err := p.Set(19); err != nil || f.sets != 1 || f.value != 19 {
		t.Errorf("Set: %v, %d calls, field value %v", err, f.sets, f.value)
	}

	if err := p.Flush(); err != nil {
		t.Fatal(err)
	}
	if f.value != 23 {
		t.Errorf("field value %v after Flush, want 23", f.value)
	}
	if _, ok := p.Pending(); ok {
		t.Error("write still pending after Flush")
	}
	if err := p.Flush(); err != nil || f.sets != 2 {
		t.Errorf("Flush without pending write: %v, %d setter calls", err, f.sets)
	}
	f.value = 25 // changed on the field
	if v := realOf(t, p); v != 25 {
		t.Errorf("read %v after Flush, want the getter's 25", v)
	}
}

func TestWriteBehindFlushFailures(t *testing.T) {
	av, f, p, _ := newWriteBehindValue(t)
	_ = realOf(t, p)
	clientWrite(t, p, 23)

	f.setErr = errors.New("asleep")
	if err := p.Flush(); err == nil {
		t.Error("Flush succeeded with the field device asleep")
	}
	if v, ok := p.Pending(); !ok || v != 23 {
		t.Errorf("Pending() = %v, %v after a failed Flush, want 23", v, ok)
	}
	wantReliability(t, av, bacnet.ReliabilityCommunicationFailure)

	// Refused by the field device: the write is dropped.
	f.setErr = objectmodel.NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange, nil)
	var ae *objectmodel.AccessError
	if err := p.Flush(); !errors.As(err, &ae) || ae.Code != bacnet.ValueOutOfRange {
		t.Errorf("Flush refused: %v", err)
	}
	if _, ok := p.Pending(); ok {
		t.Error("refused write still pending")
	}
	f.setErr = nil
	if v := realOf(t, p); v != 21 {
		t.Errorf("read %v after a refused write, want the getter's 21", v)
	}
	wantReliability(t, av, bacnet.ReliabilityNoFaultDetected)
}

// A write kept while Flush runs is not lost.
func TestWriteBehindWriteDuringFlush(t *testing.T) {
	_, f, p, _ := newWriteBehindValue(t)
	clientWrite(t, p, 23)
	f.setHook = func() { clientWrite(t, p, 24) }
	if err := p.Flush(); err != nil {
		t.Fatal(err)
	}
	if v, ok := p.Pending(); !ok || v != 24 {
		t.Fatalf("Pending() = %v, %v, want the newer write, 24", v, ok)
	}
	if err := p.Flush(); err != nil || f.value != 24 {
		t.Errorf("second Flush: %v, field value %v", err, f.value)
	}
}

func TestWriteBehindReadOnly(t *testing.T) {
	f := &field{value: 21}
	p := objectmodel.NewRealFuncProperty(f.get, nil).WithWriteBehind(nil)
	r := &encoding.Real{}
	r.SetValue(23)
	b, _ := r.MarshalPrimitive()
	if err := p.UnmarshalValue(b); err == nil {
		t.Error("write to a read-only property accepted")
	}
}

func TestDeviceFlushWrites(t *testing.T) {
	dev := objectmodel.NewDevice(objectmodel.NewDeviceObject(
		bacnet.BACnetObjectIdentifier(uint32(bacnet.BacnetDevice)<<22|5), "Dev",
		bacnet.DeviceStatusOperational, "REQUEA", 0, "Dev", "1.0", "1.0",
		nil, nil, 1476, bacnet.SegmentationSupportBoth, 3000, 3, 0, 16))
	db := objectmodel.NewObjectDatabase(&objectmodel.RemoteDeviceCache{})
	if err := db.AddDevice(dev); err != nil {
		t.Fatal(err)
	}
	av1, f1, p1, _ := newWriteBehindValue(t)
	av2 := objectmodel.NewAnalogValueObject(2, "Other", bacnet.DegreesCelsius)
	f2 := &countingField{field: field{value: 1}}
	p2 := objectmodel.NewRealFuncProperty(f2.get, f2.set).WithWriteBehind(nil)
	_ = av2.SetProperty(bacnet.PresentValue, p2)
	for _, o := range []objectmodel.Object{av1, av2} {
		if err := db.AddObject(dev, o); err != nil {
			t.Fatal(err)
		}
	}
	clientWrite(t, p1, 23)
	clientWrite(t, p2, 2)
	f2.setErr = errors.New("asleep")

	err := dev.FlushWrites()
	if err == nil {
		t.Error("FlushWrites hid a failed write")
	}
	if f1.value != 23 {
		t.Errorf("object 1 field value %v, want 23", f1.value)
	}
	if _, ok := p2.Pending(); !ok {
		t.Error("failed write of object 2 not kept")
	}
	f2.setErr = nil
	if err := dev.FlushWrites(); err != nil || f2.value != 2 {
		t.Errorf("second FlushWrites: %v, object 2 field value %v", err, f2.value)
	}
}
