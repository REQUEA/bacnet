package objectmodel

import (
	"errors"
	"math"
	"testing"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

func TestWriteCheckVetsClientWrites(t *testing.T) {
	ao := NewAnalogOutputObject(1, "Valve", bacnet.Percent, 0)
	var seen []ClientWrite
	deny := false
	ao.SetWriteCheck(func(w ClientWrite) error {
		seen = append(seen, w)
		if deny {
			return NewAccessError(bacnet.PropertyError, bacnet.WriteAccessDenied, nil)
		}
		return nil
	})
	changes := 0
	ao.OnPresentValueChange(func() { changes++ })
	pv := ao.GetProperty(bacnet.PresentValue).(CommandableProperty)
	rd := ao.GetProperty(bacnet.RelinquishDefault)

	if err := pv.CommandAt(marshalOf(t, newReal(40)), 8); err != nil {
		t.Fatal(err)
	}
	if err := pv.CommandAt([]byte{0x00}, 8); err != nil {
		t.Fatal(err)
	}
	if err := pv.UnmarshalValue(marshalOf(t, newReal(20))); err != nil { // no priority: 16
		t.Fatal(err)
	}
	if err := rd.UnmarshalValue(marshalOf(t, newReal(10))); err != nil {
		t.Fatal(err)
	}
	want := []ClientWrite{
		{Property: bacnet.PresentValue, Priority: 8},
		{Property: bacnet.PresentValue, Priority: 8, Relinquish: true},
		{Property: bacnet.PresentValue, Priority: 16},
		{Property: bacnet.RelinquishDefault},
	}
	if len(seen) != len(want) {
		t.Fatalf("check saw %v, want %v", seen, want)
	}
	for i := range want {
		if seen[i] != want[i] {
			t.Errorf("write %d seen as %+v, want %+v", i, seen[i], want[i])
		}
	}

	// Refused: nothing changes, and no change is notified.
	deny = true
	changes = 0
	wantAccessError(t, pv.CommandAt(marshalOf(t, newReal(90)), 8), bacnet.PropertyError, bacnet.WriteAccessDenied)
	wantAccessError(t, pv.CommandAt([]byte{0x00}, 16), bacnet.PropertyError, bacnet.WriteAccessDenied)
	wantAccessError(t, rd.UnmarshalValue(marshalOf(t, newReal(70))), bacnet.PropertyError, bacnet.WriteAccessDenied)
	if v, p := ao.GetPresentValue(), ao.CurrentCommandPriority(); v != 20 || p != 16 {
		t.Errorf("present value %v at %d after refused writes, want 20 at 16", v, p)
	}
	if ao.RelinquishDefault() != 10 || changes != 0 {
		t.Errorf("relinquish default %v, %d changes after refused writes", ao.RelinquishDefault(), changes)
	}

	// The application is not vetted.
	seen = nil
	if err := ao.Command(55, 4); err != nil {
		t.Fatal(err)
	}
	if err := ao.Relinquish(16); err != nil {
		t.Fatal(err)
	}
	if err := ao.SetRelinquishDefault(5); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 0 {
		t.Errorf("application writes vetted: %v", seen)
	}

	// A priority out of range is refused before the check is asked.
	wantAccessError(t, pv.CommandAt(marshalOf(t, newReal(1)), 6), bacnet.PropertyError, bacnet.WriteAccessDenied)
	if len(seen) != 0 {
		t.Errorf("check asked about priority 6: %v", seen)
	}
}

func TestWriteCheckErrors(t *testing.T) {
	bo := NewBinaryOutputObject(1, "Fan", bacnet.BinaryInactive)
	pv := bo.GetProperty(bacnet.PresentValue).(CommandableProperty)
	active := marshalOf(t, encoding.NewEnumerated(uint32(bacnet.BinaryActive)))

	// Any error refuses the write with WriteAccessDenied, and stays wrapped.
	plain := errors.New("piloting disabled")
	bo.SetWriteCheck(func(ClientWrite) error { return plain })
	err := pv.CommandAt(active, 8)
	wantAccessError(t, err, bacnet.PropertyError, bacnet.WriteAccessDenied)
	if !errors.Is(err, plain) {
		t.Errorf("error %v does not wrap the check's", err)
	}

	// An AccessError chooses the class and code.
	bo.SetWriteCheck(func(ClientWrite) error {
		return NewAccessError(bacnet.DeviceError, bacnet.DeviceBusy, nil)
	})
	wantAccessError(t, pv.CommandAt(active, 8), bacnet.DeviceError, bacnet.DeviceBusy)

	// nil removes the check.
	bo.SetWriteCheck(nil)
	if err := pv.CommandAt(active, 8); err != nil {
		t.Fatal(err)
	}
	if bo.GetPresentValue() != bacnet.BinaryActive {
		t.Errorf("present value %v, want active", bo.GetPresentValue())
	}
}

func TestCommandableValueAccessors(t *testing.T) {
	check := func(ClientWrite) error { return errors.New("no") }

	// Not commandable.
	plain := []interface {
		SetWriteCheck(WriteCheck) error
	}{
		NewAnalogValueObject(1, "a", bacnet.Percent),
		NewBinaryValueObject(1, "b"),
		NewMultiStateValueObject(1, "m", []string{"x", "y"}),
		NewIntegerValueObject(1, "i", 0, bacnet.NoUnits),
		NewPositiveIntegerValueObject(1, "p", 0, bacnet.NoUnits),
	}
	for _, o := range plain {
		if err := o.SetWriteCheck(check); !errors.Is(err, ErrNotCommandable) {
			t.Errorf("%T: SetWriteCheck = %v, want ErrNotCommandable", o, err)
		}
	}
	if _, err := NewAnalogValueObject(1, "a", bacnet.Percent).PrioritySlots(); !errors.Is(err, ErrNotCommandable) {
		t.Errorf("PrioritySlots of a plain AV = %v", err)
	}
	if _, err := NewBinaryValueObject(1, "b").RelinquishDefault(); !errors.Is(err, ErrNotCommandable) {
		t.Errorf("RelinquishDefault of a plain BV = %v", err)
	}
	if err := NewMultiStateValueObject(1, "m", []string{"x"}).SetRelinquishDefault(1); !errors.Is(err, ErrNotCommandable) {
		t.Errorf("SetRelinquishDefault of a plain MSV = %v", err)
	}

	// Commandable.
	mv := NewCommandableMultiStateValueObject(1, "Mode", []string{"Off", "Eco", "Comfort"}, 1)
	if err := mv.SetWriteCheck(check); err != nil {
		t.Fatal(err)
	}
	wantAccessError(t, mv.GetProperty(bacnet.PresentValue).(CommandableProperty).CommandAt(marshalOf(t, newUnsigned(2)), 8),
		bacnet.PropertyError, bacnet.WriteAccessDenied)
	if err := mv.Command(3, 10); err != nil {
		t.Fatal(err)
	}
	slots, err := mv.PrioritySlots()
	if err != nil || slots[9] == nil || *slots[9] != 3 || slots[7] != nil {
		t.Errorf("slots %v, %v; want state 3 at 10 only", slots, err)
	}
	wantAccessError(t, mv.SetRelinquishDefault(4), bacnet.PropertyError, bacnet.ValueOutOfRange)
	if err := mv.SetRelinquishDefault(2); err != nil {
		t.Fatal(err)
	}
	if rd, err := mv.RelinquishDefault(); err != nil || rd != 2 {
		t.Errorf("relinquish default %v, %v; want 2", rd, err)
	}

	iv := NewCommandableIntegerValueObject(1, "Offset", bacnet.NoUnits, -3)
	_ = iv.Command(-7, 1)
	if slots, _ := iv.PrioritySlots(); slots[0] == nil || *slots[0] != -7 {
		t.Errorf("integer slots %v", slots)
	}
	if rd, _ := iv.RelinquishDefault(); rd != -3 {
		t.Errorf("integer relinquish default %v", rd)
	}

	pv := NewCommandablePositiveIntegerValueObject(1, "Count", bacnet.NoUnits, 0)
	if err := pv.SetRelinquishDefault(math.MaxUint32); err != nil {
		t.Fatal(err)
	}
	if rd, _ := pv.RelinquishDefault(); rd != math.MaxUint32 {
		t.Errorf("positive integer relinquish default %v", rd)
	}
}

func TestPrioritySlots(t *testing.T) {
	ao := NewAnalogOutputObject(1, "Valve", bacnet.Percent, 0)
	_ = ao.Command(25, 3)
	_ = ao.Command(60, 16)
	slots := ao.PrioritySlots()
	for i, s := range slots {
		switch i + 1 {
		case 3:
			if s == nil || *s != 25 {
				t.Errorf("priority 3: %v, want 25", s)
			}
		case 16:
			if s == nil || *s != 60 {
				t.Errorf("priority 16: %v, want 60", s)
			}
		default:
			if s != nil {
				t.Errorf("priority %d: %v, want none", i+1, *s)
			}
		}
	}
	// A copy: changing it changes nothing.
	*slots[2] = 99
	_ = ao.Relinquish(3)
	if s := ao.PrioritySlots(); s[2] != nil || ao.GetPresentValue() != 60 {
		t.Errorf("after relinquishing 3: slot %v, present value %v", s[2], ao.GetPresentValue())
	}

	// Restoring slots before the change handler is registered notifies nothing.
	bo := NewBinaryOutputObject(1, "Fan", bacnet.BinaryInactive)
	_ = bo.Command(bacnet.BinaryActive, 8)
	if err := bo.SetRelinquishDefault(bacnet.BinaryActive); err != nil {
		t.Fatal(err)
	}
	if s := bo.PrioritySlots(); s[7] == nil || *s[7] != bacnet.BinaryActive || bo.RelinquishDefault() != bacnet.BinaryActive {
		t.Errorf("binary slots %v, relinquish default %v", s, bo.RelinquishDefault())
	}
	mo := NewMultiStateOutputObject(1, "Speed", []string{"Half", "Full"}, 1)
	_ = mo.Command(2, 5)
	if s := mo.PrioritySlots(); s[4] == nil || *s[4] != 2 {
		t.Errorf("multi-state slots %v", s)
	}
}

func TestPresentValueLimits(t *testing.T) {
	ao := NewAnalogOutputObject(1, "Setpoint", bacnet.DegreesCelsius, 20)
	if err := ao.SetPresentValueLimits(5, 30); err != nil {
		t.Fatal(err)
	}
	if v := ao.GetProperty(bacnet.MinPresValue).GetValue().(*encoding.Real).Value(); v != 5 {
		t.Errorf("Min_Pres_Value %v, want 5", v)
	}
	if v := ao.GetProperty(bacnet.MaxPresValue).GetValue().(*encoding.Real).Value(); v != 30 {
		t.Errorf("Max_Pres_Value %v, want 30", v)
	}
	if ao.GetProperty(bacnet.MinPresValue).IsWritable() || ao.GetProperty(bacnet.MaxPresValue).IsWritable() {
		t.Error("the limits are writable")
	}

	pv := ao.GetProperty(bacnet.PresentValue).(CommandableProperty)
	wantAccessError(t, pv.CommandAt(marshalOf(t, newReal(31)), 8), bacnet.PropertyError, bacnet.ValueOutOfRange)
	wantAccessError(t, pv.CommandAt(marshalOf(t, newReal(float32(math.NaN()))), 8), bacnet.PropertyError, bacnet.ValueOutOfRange)
	wantAccessError(t, ao.Command(4.9, 8), bacnet.PropertyError, bacnet.ValueOutOfRange)
	wantAccessError(t, ao.GetProperty(bacnet.RelinquishDefault).UnmarshalValue(marshalOf(t, newReal(40))),
		bacnet.PropertyError, bacnet.ValueOutOfRange)
	wantAccessError(t, ao.SetRelinquishDefault(0), bacnet.PropertyError, bacnet.ValueOutOfRange)
	if ao.CurrentCommandPriority() != 0 || ao.RelinquishDefault() != 20 {
		t.Errorf("a refused value was applied: priority %d, relinquish default %v", ao.CurrentCommandPriority(), ao.RelinquishDefault())
	}
	for _, v := range []float32{5, 30} {
		if err := pv.CommandAt(marshalOf(t, newReal(v)), 8); err != nil {
			t.Errorf("%v refused: %v", v, err)
		}
	}
	if err := pv.CommandAt([]byte{0x00}, 8); err != nil {
		t.Errorf("relinquish refused: %v", err)
	}

	// New limits that leave a commanded value out are refused, changing nothing.
	_ = ao.Command(25, 10)
	if err := ao.SetPresentValueLimits(0, 22); err == nil {
		t.Error("limits leaving priority 10 out accepted")
	}
	if err := ao.SetPresentValueLimits(21, 30); err == nil {
		t.Error("limits leaving the relinquish default out accepted")
	}
	if err := ao.SetPresentValueLimits(10, 5); err == nil {
		t.Error("min above max accepted")
	}
	if err := ao.SetPresentValueLimits(float32(math.NaN()), 5); err == nil {
		t.Error("NaN limit accepted")
	}
	if v := ao.GetProperty(bacnet.MaxPresValue).GetValue().(*encoding.Real).Value(); v != 30 {
		t.Errorf("Max_Pres_Value %v after refused limits, want 30", v)
	}
	if err := ao.Command(30, 9); err != nil {
		t.Errorf("old range no longer applies: %v", err)
	}

	// Commandable AV; a plain one has no limits.
	av := NewCommandableAnalogValueObject(1, "Setpoint", bacnet.DegreesCelsius, 0)
	if err := av.SetPresentValueLimits(-10, 10); err != nil {
		t.Fatal(err)
	}
	wantAccessError(t, av.Command(11, 8), bacnet.PropertyError, bacnet.ValueOutOfRange)
	if err := NewAnalogValueObject(1, "a", bacnet.Percent).SetPresentValueLimits(0, 1); !errors.Is(err, ErrNotCommandable) {
		t.Errorf("plain AV: %v, want ErrNotCommandable", err)
	}
	// A new AO has no limits.
	if NewAnalogOutputObject(2, "x", bacnet.Percent, 0).GetProperty(bacnet.MinPresValue) != nil {
		t.Error("Min_Pres_Value on an AO without limits")
	}
}
